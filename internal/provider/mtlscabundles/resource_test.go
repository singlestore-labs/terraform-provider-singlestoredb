package mtlscabundles_test

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/examples"
	providerconfig "github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/config"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/mtlscabundles"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/testutil"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

const resourceAddress = "singlestoredb_mtls_ca_bundle.this"

var clusterID = uuid.MustParse("3ca3d359-021d-45ed-86cb-38b8d14ac507")

// fakeAPI simulates the asynchronous CA bundle endpoints as probed: an upload
// lands after landAfter GETs and returns 404 until then, a removal completes
// after removeAfter GETs and returns the old bundle until then, a DELETE while
// an upload is in flight is ignored, and a second POST while one is in flight
// is accepted.
type fakeAPI struct {
	t  *testing.T
	mu sync.Mutex

	bundle   *management.CABundle
	inFlight *string
	landIn   int
	removeIn int

	landAfter   int
	removeAfter int
	// uploadFails makes a landing upload report ERROR instead.
	uploadFails bool
	// unauthorizedGETs makes the next GETs return 401.
	unauthorizedGETs int
	// unauthorizedAfterPost sets unauthorizedGETs on the next POST.
	unauthorizedAfterPost int
	// acceptThenFailPost makes the next POST land the bundle but answer 429,
	// so the HTTP client retries it and gets 409.
	acceptThenFailPost bool
	// swapAfterGETs, when positive, installs swapTo after that many more GETs.
	swapAfterGETs int
	swapTo        string
	// conflictWithoutBundle makes the next POST answer 409 although nothing
	// is in place, as when a removal runs between POST and GET.
	conflictWithoutBundle bool
	// pendingGETs keeps the bundle PENDING for that many more GETs.
	pendingGETs int
	// lostPostResponses makes every POST land the bundle but answer 503 with
	// Retry-After: 0, so the HTTP client retries at once and gives up.
	lostPostResponses bool
	// rejectPost, when set, is the status code the next POST answers with.
	rejectPost int
	// failDeletes makes DELETE answer 403.
	failDeletes bool
	// unreadableGETs makes GET answer 200 with an HTML body.
	unreadableGETs bool

	posts, deletes int
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()

	return &fakeAPI{t: t, landAfter: 2, removeAfter: 2}
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) { //nolint:cyclop // One case per endpoint.
	f.mu.Lock()
	defer f.mu.Unlock()

	bundlePath := "/v2/clusters/" + clusterID.String() + "/caBundle"
	switch {
	case r.URL.Path == "/v2/clusters/"+clusterID.String() && r.Method == http.MethodGet:
		writeJSON(w, management.Cluster{ClusterID: &clusterID, Name: "c", State: ptr(management.ClusterStateACTIVE)})
	case r.URL.Path == bundlePath && r.Method == http.MethodGet:
		f.get(w)
	case r.URL.Path == bundlePath && r.Method == http.MethodPost:
		f.post(w, r)
	case r.URL.Path == bundlePath && r.Method == http.MethodDelete:
		f.deletes++
		if f.failDeletes {
			w.WriteHeader(http.StatusForbidden)

			return
		}
		if f.bundle != nil && f.bundle.CaBundle != "" && f.inFlight == nil {
			f.removeIn = f.removeAfter
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	}
}

func (f *fakeAPI) get(w http.ResponseWriter) { //nolint:cyclop // One case per simulated behavior.
	if f.unreadableGETs {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>maintenance</html>"))

		return
	}

	if f.unauthorizedGETs > 0 {
		f.unauthorizedGETs--
		w.WriteHeader(http.StatusUnauthorized)

		return
	}

	if f.swapAfterGETs > 0 {
		if f.swapAfterGETs--; f.swapAfterGETs == 0 {
			f.bundle = &management.CABundle{State: management.CABundleStateUPLOADED, CaBundle: f.swapTo}
		}
	}

	if f.pendingGETs > 0 && f.bundle != nil {
		if f.pendingGETs--; f.pendingGETs == 0 {
			f.bundle.State = management.CABundleStateUPLOADED
		}
	}

	if f.inFlight != nil {
		if f.landIn--; f.landIn <= 0 {
			if f.uploadFails {
				f.bundle = &management.CABundle{State: management.CABundleStateERROR, ErrorMessage: ptr("invalid certificate")}
			} else {
				f.bundle = &management.CABundle{State: management.CABundleStateUPLOADED, CaBundle: *f.inFlight}
			}
			f.inFlight = nil
		}
	}

	if f.removeIn > 0 {
		if f.removeIn--; f.removeIn == 0 {
			f.bundle = nil
		}
	}

	if f.bundle == nil {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, "cluster (%s) has no CA bundle", clusterID)

		return
	}

	writeJSON(w, f.bundle)
}

func (f *fakeAPI) post(w http.ResponseWriter, r *http.Request) {
	f.posts++
	body, err := io.ReadAll(r.Body)
	require.NoError(f.t, err)
	var upload management.CABundleUpload
	require.NoError(f.t, json.Unmarshal(body, &upload))

	if f.lostPostResponses {
		if f.bundle == nil {
			f.bundle = &management.CABundle{State: management.CABundleStateUPLOADED, CaBundle: upload.CaBundle}
		}
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusServiceUnavailable)

		return
	}

	if code := f.rejectPost; code != 0 {
		f.rejectPost = 0
		w.WriteHeader(code)
		_, _ = fmt.Fprintf(w, "rejected with %d", code)

		return
	}

	if f.acceptThenFailPost {
		f.acceptThenFailPost = false
		f.bundle = &management.CABundle{State: management.CABundleStateUPLOADED, CaBundle: upload.CaBundle}
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)

		return
	}

	if f.conflictWithoutBundle || (f.bundle != nil && f.bundle.CaBundle != "") {
		f.conflictWithoutBundle = false
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte("the CA bundle you are trying to add already exists"))

		return
	}

	f.inFlight = &upload.CaBundle
	f.landIn = f.landAfter
	f.unauthorizedGETs, f.unauthorizedAfterPost = f.unauthorizedAfterPost, 0
	writeJSON(w, map[string]string{"clusterID": clusterID.String()})
}

func (f *fakeAPI) set(fn func(f *fakeAPI)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeAPI) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.posts, f.deletes
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(testutil.MustJSON(v))
}

func ptr[T any](v T) *T { return &v }

func startFake(t *testing.T) (*fakeAPI, string) {
	t.Helper()

	mtlscabundles.ShortenWaits(t)
	f := newFakeAPI(t)
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)

	return f, server.URL
}

func bundleConfig(caBundle string) string {
	return testutil.UpdatableConfig(examples.MTLSCABundleResource).
		WithMTLSCABundleResource("this")("cluster_id", cty.StringVal(clusterID.String())).
		WithMTLSCABundleResource("this")("ca_bundle", cty.StringVal(caBundle)).
		String()
}

func unitTest(t *testing.T, url string, steps ...resource.TestStep) {
	t.Helper()

	testutil.UnitTest(t, testutil.UnitTestConfig{APIServiceURL: url, APIKey: testutil.UnusedAPIKey}, resource.TestCase{Steps: steps})
}

func TestMTLSCABundleCRUD(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	ca2, _ := mtlscabundles.NewTestCAPEM(t, "ca-2")

	unitTest(t, url,
		resource.TestStep{
			Config: bundleConfig(ca1),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(resourceAddress, "id", clusterID.String()),
				resource.TestCheckResourceAttr(resourceAddress, "cluster_id", clusterID.String()),
				resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
			),
		},
		resource.TestStep{
			ResourceName:      resourceAddress,
			ImportState:       true,
			ImportStateVerify: true,
		},
		resource.TestStep{
			// Replacement removes the old bundle before uploading the new one;
			// otherwise POST would return 409.
			Config: bundleConfig(ca2),
			Check:  resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca2),
		},
	)

	posts, deletes := f.counts()
	require.Equal(t, 2, posts)
	require.Equal(t, 2, deletes, "one for the replacement, one for destroy")
	require.Nil(t, f.bundle, "destroy removed the bundle")
}

func TestMTLSCABundleExistingBundle(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	other, _ := mtlscabundles.NewTestCAPEM(t, "other")
	f.set(func(f *fakeAPI) {
		f.bundle = &management.CABundle{State: management.CABundleStateUPLOADED, CaBundle: other}
	})

	unitTest(t, url, resource.TestStep{
		Config:      bundleConfig(ca1),
		ExpectError: regexp.MustCompile(`(?s)already has an mTLS CA bundle.*terraform import`),
	})

	_, deletes := f.counts()
	require.Zero(t, deletes, "nothing was saved, so the other bundle is left alone")
	require.Equal(t, other, f.bundle.CaBundle)
}

// TestMTLSCABundleRetriedPostConflict covers a POST that is accepted but
// answers 429: the HTTP client retries it, and the retry gets 409 because the
// first attempt landed. GET returns the same bundle, so Create succeeds.
func TestMTLSCABundleRetriedPostConflict(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.acceptThenFailPost = true })

	unitTest(t, url, resource.TestStep{
		Config: bundleConfig(ca1),
		Check:  resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
	})

	posts, _ := f.counts()
	require.Equal(t, 2, posts, "the HTTP client retried the POST")
}

// TestMTLSCABundleConflictAfterFailedRemoval covers a 409 whose GET shows the
// same bundle in ERROR after a failed removal. The bundle is in place, as Read
// treats it, so Create finishes at once instead of waiting for UPLOADED,
// timing out, and saving a tainted resource whose replacement removes it.
func TestMTLSCABundleConflictAfterFailedRemoval(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) {
		f.bundle = &management.CABundle{State: management.CABundleStateERROR, CaBundle: ca1, ErrorMessage: ptr("removal failed")}
	})

	unitTest(t, url, resource.TestStep{
		Config: bundleConfig(ca1),
		Check: func(*terraform.State) error {
			posts, deletes := f.counts()
			require.Equal(t, 1, posts)
			require.Zero(t, deletes, "the bundle in place was adopted, not replaced")

			return nil
		},
	})
}

// TestMTLSCABundleLostPostResponses covers a POST that lands while every
// response is lost until the HTTP client gives up: Create saves the resource
// as tainted, so the next apply removes the bundle and uploads it again.
func TestMTLSCABundleLostPostResponses(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.lostPostResponses = true })

	unitTest(t, url,
		resource.TestStep{
			Config:      bundleConfig(ca1),
			ExpectError: regexp.MustCompile(`(?s)giving up after \d+ attempt.*saved as tainted`),
		},
		resource.TestStep{
			PreConfig: func() { f.set(func(f *fakeAPI) { f.lostPostResponses = false }) },
			Config:    bundleConfig(ca1),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
				notTainted,
				func(*terraform.State) error {
					_, deletes := f.counts()
					require.Equal(t, 1, deletes, "the bundle the lost POST uploaded was removed before uploading again")

					return nil
				},
			),
		},
	)
}

// TestMTLSCABundleLostPostResponsesThenDestroy covers giving up after lost
// POST responses: destroy removes the bundle the POST uploaded.
func TestMTLSCABundleLostPostResponsesThenDestroy(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.lostPostResponses = true })

	testutil.UnitTest(t, testutil.UnitTestConfig{APIServiceURL: url, APIKey: testutil.UnusedAPIKey}, resource.TestCase{
		Steps: []resource.TestStep{{
			Config:      bundleConfig(ca1),
			ExpectError: regexp.MustCompile(`saved as tainted`),
		}},
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.bundle != nil {
				return fmt.Errorf("destroy left the bundle in place: %s", f.bundle.State)
			}

			return nil
		},
	})
}

// TestMTLSCABundleConflictUnreadable covers a retried POST that gets 409
// after an earlier attempt landed, and a GET that then fails: the 409 may be
// this upload, so Create saves the resource as tainted.
func TestMTLSCABundleConflictUnreadable(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.acceptThenFailPost, f.unauthorizedGETs = true, 1 })

	unitTest(t, url,
		resource.TestStep{
			Config:      bundleConfig(ca1),
			ExpectError: regexp.MustCompile(`(?s)Unauthorized.*saved as tainted`),
		},
		resource.TestStep{
			Config: bundleConfig(ca1),
			Check: resource.ComposeAggregateTestCheckFunc(
				notTainted,
				func(*terraform.State) error {
					_, deletes := f.counts()
					require.Equal(t, 1, deletes)

					return nil
				},
			),
		},
	)
}

// TestMTLSCABundleUnconfirmedCreateLeavesOtherBundle covers a create saved
// as tainted while a different bundle is in place: refresh must not copy
// that bundle into state, or the replacement would delete it. The resource
// is dropped instead, and the next upload reports the existing bundle.
func TestMTLSCABundleUnconfirmedCreateLeavesOtherBundle(t *testing.T) {
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	ca2, _ := mtlscabundles.NewTestCAPEM(t, "ca-2")
	other := func() *management.CABundle {
		return &management.CABundle{State: management.CABundleStateUPLOADED, CaBundle: ca2}
	}

	for name, tc := range map[string]struct {
		setup         func(f *fakeAPI)
		beforeReapply func(f *fakeAPI)
	}{
		"409 whose GET fails": {
			setup: func(f *fakeAPI) { f.bundle, f.unauthorizedGETs = other(), 1 },
		},
		"lost POST responses": {
			setup:         func(f *fakeAPI) { f.bundle, f.lostPostResponses = other(), true },
			beforeReapply: func(f *fakeAPI) { f.lostPostResponses = false },
		},
		"upload timeout, then another bundle lands": {
			setup:         func(f *fakeAPI) { f.landAfter = 1 << 30 },
			beforeReapply: func(f *fakeAPI) { f.inFlight, f.bundle = nil, other() },
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, url := startFake(t)
			f.set(tc.setup)

			unitTest(t, url,
				resource.TestStep{
					Config:      bundleConfig(ca1),
					ExpectError: regexp.MustCompile(`saved as tainted`),
				},
				resource.TestStep{
					PreConfig: func() {
						if tc.beforeReapply != nil {
							f.set(tc.beforeReapply)
						}
					},
					Config:      bundleConfig(ca1),
					ExpectError: regexp.MustCompile(`already has an mTLS CA bundle`),
				},
			)

			_, deletes := f.counts()
			require.Zero(t, deletes)
			require.Equal(t, ca2, f.bundle.CaBundle)
		})
	}
}

// TestMTLSCABundleRejectedPostSavesNothing covers a 4xx: the API refused the
// upload, so Create saves nothing. A matching bundle installed afterwards is
// adopted on the next apply rather than deleted as a tainted resource's.
func TestMTLSCABundleRejectedPostSavesNothing(t *testing.T) {
	for code, wantErr := range map[int]string{
		http.StatusBadRequest: `Bad Request`,
		http.StatusNotFound:   `(?s)Cluster not found.*was not found or is terminated`,
	} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			f, url := startFake(t)
			ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
			f.set(func(f *fakeAPI) { f.rejectPost = code })

			unitTest(t, url,
				resource.TestStep{
					Config:      bundleConfig(ca1),
					ExpectError: regexp.MustCompile(wantErr),
				},
				resource.TestStep{
					PreConfig: func() {
						f.set(func(f *fakeAPI) {
							f.bundle = &management.CABundle{State: management.CABundleStateUPLOADED, CaBundle: ca1}
						})
					},
					Config: bundleConfig(ca1),
					Check: func(*terraform.State) error {
						_, deletes := f.counts()
						require.Zero(t, deletes, "nothing was saved, so nothing was replaced")

						return nil
					},
				},
			)
		})
	}
}

// TestMTLSCABundleUnknownAtPlan covers a ca_bundle that is unknown at plan,
// as with tls_self_signed_cert.cert_pem: the validator skips it at plan, and
// an invalid bundle fails at apply before it is uploaded.
func TestMTLSCABundleUnknownAtPlan(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		f, url := startFake(t)
		ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")

		unitTest(t, url, resource.TestStep{
			Config: unknownBundleConfig(t, ca1),
			Check:  resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
		})

		posts, _ := f.counts()
		require.Equal(t, 1, posts)
	})

	t.Run("invalid", func(t *testing.T) {
		f, url := startFake(t)
		ca1, key1 := mtlscabundles.NewTestCAPEM(t, "ca-1")

		unitTest(t, url, resource.TestStep{
			Config:      unknownBundleConfig(t, ca1+key1),
			ExpectError: regexp.MustCompile(`(?s)Invalid CA bundle.*PEM block 2 is "EC PRIVATE KEY"`),
		})

		posts, _ := f.counts()
		require.Zero(t, posts, "the invalid bundle was not uploaded")
	})
}

// unknownBundleConfig passes the bundle through terraform_data, whose output
// is unknown at plan until it is created.
func unknownBundleConfig(t *testing.T, caBundle string) string {
	t.Helper()

	file, diags := hclwrite.ParseConfig([]byte(bundleConfig(caBundle)), "", hcl.InitialPos)
	require.False(t, diags.HasErrors(), diags.Error())

	data := file.Body().AppendNewBlock("resource", []string{"terraform_data", "bundle"})
	data.Body().SetAttributeValue("input", cty.StringVal(caBundle))
	file.Body().FirstMatchingBlock("resource", []string{"singlestoredb_mtls_ca_bundle", "this"}).Body().
		SetAttributeTraversal("ca_bundle", hcl.Traversal{
			hcl.TraverseRoot{Name: "terraform_data"},
			hcl.TraverseAttr{Name: "bundle"},
			hcl.TraverseAttr{Name: "output"},
		})

	return string(file.Bytes())
}

// TestMTLSCABundleImportWithoutBundle covers importing a group that has no
// bundle: there is nothing to adopt, so the import fails.
func TestMTLSCABundleImportWithoutBundle(t *testing.T) {
	_, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")

	unitTest(t, url, resource.TestStep{
		Config:        bundleConfig(ca1),
		ResourceName:  resourceAddress,
		ImportState:   true,
		ImportStateId: clusterID.String(),
		ExpectError:   regexp.MustCompile(`Cannot import non-existent remote object`),
	})
}

// TestMTLSCABundleUnreadableRead covers a GET that answers 200 without a JSON
// bundle, as a proxy might during maintenance: refresh fails rather than
// treating the bundle as gone and dropping the resource.
func TestMTLSCABundleUnreadableRead(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")

	unitTest(t, url,
		resource.TestStep{Config: bundleConfig(ca1)},
		resource.TestStep{
			PreConfig:    func() { f.set(func(f *fakeAPI) { f.unreadableGETs = true }) },
			RefreshState: true,
			ExpectError:  regexp.MustCompile(`(?s)unreadable response.*Content-Type "text/html"`),
		},
		resource.TestStep{
			PreConfig: func() { f.set(func(f *fakeAPI) { f.unreadableGETs = false }) },
			Config:    bundleConfig(ca1),
			Check:     resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
		},
	)

	posts, _ := f.counts()
	require.Equal(t, 1, posts, "the resource stayed in state, so it was not uploaded again")
}

// TestMTLSCABundleFailedDelete covers a DELETE the API refuses: destroy fails
// and keeps the resource, and the next destroy removes the bundle.
func TestMTLSCABundleFailedDelete(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")

	unitTest(t, url,
		resource.TestStep{Config: bundleConfig(ca1)},
		resource.TestStep{
			PreConfig:   func() { f.set(func(f *fakeAPI) { f.failDeletes = true }) },
			Config:      bundleConfig(ca1),
			Destroy:     true,
			ExpectError: regexp.MustCompile(`status code Forbidden`),
		},
		resource.TestStep{
			PreConfig: func() { f.set(func(f *fakeAPI) { f.failDeletes = false }) },
			Config:    bundleConfig(ca1),
			Check: func(*terraform.State) error {
				posts, _ := f.counts()
				require.Equal(t, 1, posts, "the resource stayed in state, so it was not uploaded again")

				return nil
			},
		},
	)

	_, deletes := f.counts()
	require.Equal(t, 2, deletes, "the refused DELETE and the final one")
	require.Nil(t, f.bundle, "the final destroy removed the bundle")
}

// TestMTLSCABundleConflictWithoutBundle covers a 409 whose GET finds no
// bundle: there is nothing to import, so the error says to apply again.
func TestMTLSCABundleConflictWithoutBundle(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.conflictWithoutBundle = true })

	unitTest(t, url, resource.TestStep{
		Config:      bundleConfig(ca1),
		ExpectError: regexp.MustCompile(`(?s)changed during the upload.*Run terraform apply again`),
	})
}

// TestMTLSCABundleConflictPending covers a 409 whose GET shows the same
// bundle still PENDING: Create waits for UPLOADED instead of returning early.
func TestMTLSCABundleConflictPending(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) {
		f.bundle = &management.CABundle{State: management.CABundleStatePENDING, CaBundle: ca1}
		f.pendingGETs = 3
	})

	unitTest(t, url, resource.TestStep{
		Config: bundleConfig(ca1),
		Check: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.bundle.State != management.CABundleStateUPLOADED {
				return fmt.Errorf("create returned while the bundle was %s", f.bundle.State)
			}

			return nil
		},
	})

	posts, _ := f.counts()
	require.Equal(t, 1, posts)
}

// TestMTLSCABundleClusterIDSpelling checks that Read keeps the configured
// cluster_id spelling. The validator accepts any form uuid.Parse does; a
// canonicalized value would differ from config and force a replacement on
// every plan. The test framework fails a step whose post-apply plan is not
// empty.
func TestMTLSCABundleClusterIDSpelling(t *testing.T) {
	_, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")

	for _, spelling := range []string{
		strings.ToUpper(clusterID.String()),
		strings.ReplaceAll(clusterID.String(), "-", ""),
	} {
		t.Run(spelling, func(t *testing.T) {
			cfg := testutil.UpdatableConfig(bundleConfig(ca1)).
				WithMTLSCABundleResource("this")("cluster_id", cty.StringVal(spelling)).
				String()

			unitTest(t, url,
				resource.TestStep{
					Config: cfg,
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr(resourceAddress, "cluster_id", spelling),
						resource.TestCheckResourceAttr(resourceAddress, "id", clusterID.String()),
					),
				},
				resource.TestStep{
					RefreshState: true,
					Check:        resource.TestCheckResourceAttr(resourceAddress, "cluster_id", spelling),
				},
			)
		})
	}
}

// TestMTLSCABundleEquivalentSpellings checks that a ca_bundle with the same
// certificates, or another spelling of the same cluster_id (as after an
// import), plans no change. Both arguments force replacement, which would
// remove the group's bundle.
func TestMTLSCABundleEquivalentSpellings(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	ca2, _ := mtlscabundles.NewTestCAPEM(t, "ca-2")

	reformatted := testutil.UpdatableConfig(bundleConfig(strings.ReplaceAll(ca1+"# Second CA\n"+ca2, "\n", "\r\n"))).
		WithMTLSCABundleResource("this")("cluster_id", cty.StringVal(strings.ToUpper(clusterID.String()))).
		String()

	unitTest(t, url,
		resource.TestStep{Config: bundleConfig(ca1 + ca2)},
		resource.TestStep{Config: reformatted, PlanOnly: true},
		resource.TestStep{
			// A different certificate is a change.
			Config:             bundleConfig(ca2 + ca1),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
	)

	posts, _ := f.counts()
	require.Equal(t, 1, posts)
}

func TestMTLSCABundleInvalidBundleFailsAtPlan(t *testing.T) {
	f, url := startFake(t)
	ca1, key1 := mtlscabundles.NewTestCAPEM(t, "ca-1")

	unitTest(t, url, resource.TestStep{
		Config:      bundleConfig(ca1 + key1),
		PlanOnly:    true,
		ExpectError: regexp.MustCompile(`PEM block 2 is "EC PRIVATE KEY"`),
	})

	posts, _ := f.counts()
	require.Zero(t, posts)
}

// TestMTLSCABundleDrift covers Read mirroring the API: a removed bundle, or
// an empty one after a failed upload, plans a create; a different bundle is
// stored and plans a replacement.
func TestMTLSCABundleDrift(t *testing.T) {
	for name, gone := range map[string]*management.CABundle{
		"removed":       nil,
		"failed upload": {State: management.CABundleStateERROR},
	} {
		t.Run(name, func(t *testing.T) {
			f, url := startFake(t)
			ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")

			unitTest(t, url,
				resource.TestStep{Config: bundleConfig(ca1)},
				resource.TestStep{
					PreConfig:          func() { f.set(func(f *fakeAPI) { f.bundle = gone }) },
					Config:             bundleConfig(ca1),
					PlanOnly:           true,
					ExpectNonEmptyPlan: true,
				},
			)
		})
	}

	t.Run("different bundle", func(t *testing.T) {
		f, url := startFake(t)
		ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
		other, _ := mtlscabundles.NewTestCAPEM(t, "other")

		unitTest(t, url,
			resource.TestStep{Config: bundleConfig(ca1)},
			resource.TestStep{
				PreConfig: func() {
					f.set(func(f *fakeAPI) {
						f.bundle = &management.CABundle{State: management.CABundleStateUPLOADED, CaBundle: other}
					})
				},
				RefreshState:       true,
				ExpectNonEmptyPlan: true,
				Check: func(s *terraform.State) error {
					if _, ok := s.RootModule().Resources[resourceAddress]; ok {
						return fmt.Errorf("%s is still in state", resourceAddress)
					}

					return nil
				},
			},
			resource.TestStep{
				// The bundle Terraform did not upload is left in place.
				Config:      bundleConfig(ca1),
				ExpectError: regexp.MustCompile(`(?s)already has an mTLS CA bundle.*terraform import`),
			},
		)

		_, deletes := f.counts()
		require.Zero(t, deletes)
		require.Equal(t, other, f.bundle.CaBundle)
	})
}

// TestMTLSCABundleFailedRemovalKeepsResource checks that ERROR with the
// bundle still in place (a failed removal) keeps the resource, and that a
// replacement from there removes and uploads again.
func TestMTLSCABundleFailedRemovalKeepsResource(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	ca2, _ := mtlscabundles.NewTestCAPEM(t, "ca-2")

	unitTest(t, url,
		resource.TestStep{Config: bundleConfig(ca1)},
		resource.TestStep{
			PreConfig: func() {
				f.set(func(f *fakeAPI) {
					f.bundle = &management.CABundle{State: management.CABundleStateERROR, CaBundle: ca1, ErrorMessage: ptr("removal failed")}
				})
			},
			Config:   bundleConfig(ca1),
			PlanOnly: true,
		},
		resource.TestStep{
			Config: bundleConfig(ca2),
			Check: func(*terraform.State) error {
				require.Equal(t, ca2, f.bundle.CaBundle)

				return nil
			},
		},
	)
}

// TestMTLSCABundleUploadTimeout covers an upload that does not land within
// the timeout: Create fails but saves the resource, Terraform taints it, and
// the next apply finds nothing to delete and uploads again.
func TestMTLSCABundleUploadTimeout(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.landAfter = 1 << 30 })

	unitTest(t, url,
		resource.TestStep{
			Config:      bundleConfig(ca1),
			ExpectError: regexp.MustCompile(`(?s)timed out after .*last observed: HTTP 404.*saved as tainted`),
		},
		resource.TestStep{
			PreConfig: func() { f.set(func(f *fakeAPI) { f.inFlight, f.landAfter = nil, 2 }) },
			Config:    bundleConfig(ca1),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
				notTainted,
				func(*terraform.State) error {
					posts, deletes := f.counts()
					require.Equal(t, 2, posts, "the tainted resource is replaced")
					require.Zero(t, deletes, "nothing landed, so nothing to delete")

					return nil
				},
			),
		},
	)
}

// TestMTLSCABundleUploadTimeoutLandsLate covers an upload that lands after
// the timeout: the next apply deletes it and uploads again.
func TestMTLSCABundleUploadTimeoutLandsLate(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.landAfter = 1 << 30 })

	unitTest(t, url,
		resource.TestStep{
			Config:      bundleConfig(ca1),
			ExpectError: regexp.MustCompile(`saved as tainted`),
		},
		resource.TestStep{
			PreConfig: func() { f.set(func(f *fakeAPI) { f.landIn, f.landAfter = 0, 2 }) },
			Config:    bundleConfig(ca1),
			Check: resource.ComposeAggregateTestCheckFunc(
				notTainted,
				func(*terraform.State) error {
					posts, deletes := f.counts()
					require.Equal(t, 2, posts)
					require.Equal(t, 1, deletes, "the late upload was deleted before uploading again")
					require.Equal(t, ca1, f.bundle.CaBundle)

					return nil
				},
			),
		},
	)
}

// TestMTLSCABundleUploadError covers a failed upload: GET reports ERROR,
// which may be left by an earlier attempt, so Create waits for the timeout
// and reports the error message.
func TestMTLSCABundleUploadError(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.uploadFails = true })

	unitTest(t, url, resource.TestStep{
		Config:      bundleConfig(ca1),
		ExpectError: regexp.MustCompile(`(?s)timed out after .*state ERROR.*error: invalid certificate`),
	})
}

func TestMTLSCABundleUploadUnauthorized(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.unauthorizedAfterPost = 1 })

	unitTest(t, url, resource.TestStep{
		Config:      bundleConfig(ca1),
		ExpectError: regexp.MustCompile(`(?s)authentication or authorization failure.*saved as tainted`),
	})
}

// TestMTLSCABundleUnconfirmedUploadThenDestroy covers destroy right after
// an accepted upload whose wait failed early: GET still answers 404 while it
// is in flight, so destroy waits for it to land and removes it rather than
// dropping the resource and leaving the bundle behind.
func TestMTLSCABundleUnconfirmedUploadThenDestroy(t *testing.T) {
	f, url := startFake(t)
	mtlscabundles.SetUploadTimeout(t, time.Minute)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.unauthorizedAfterPost, f.landAfter = 1, 5 })

	testutil.UnitTest(t, testutil.UnitTestConfig{APIServiceURL: url, APIKey: testutil.UnusedAPIKey}, resource.TestCase{
		Steps: []resource.TestStep{{
			Config:      bundleConfig(ca1),
			ExpectError: regexp.MustCompile(`saved as tainted`),
		}},
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.inFlight != nil || f.bundle != nil {
				return fmt.Errorf("destroy left the upload in place (in flight: %t)", f.inFlight != nil)
			}
			if f.deletes != 1 {
				return fmt.Errorf("want 1 DELETE, got %d", f.deletes)
			}

			return nil
		},
	})
}

// TestMTLSCABundleUnconfirmedUploadNeverLands covers an unconfirmed upload
// that never lands: destroy accepts the absence once the grace period ends.
func TestMTLSCABundleUnconfirmedUploadNeverLands(t *testing.T) {
	f, url := startFake(t)
	mtlscabundles.SetUploadTimeout(t, 3*time.Second)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.unauthorizedAfterPost, f.landAfter = 1, 1<<30 })

	unitTest(t, url, resource.TestStep{
		Config:      bundleConfig(ca1),
		ExpectError: regexp.MustCompile(`saved as tainted`),
	})

	_, deletes := f.counts()
	require.Zero(t, deletes)
}

// TestMTLSCABundleUnconfirmedUploadKeptByRefresh covers a refresh during the
// grace period: a 404 may be the upload in flight, so the resource stays.
func TestMTLSCABundleUnconfirmedUploadKeptByRefresh(t *testing.T) {
	f, url := startFake(t)
	mtlscabundles.SetUploadTimeout(t, time.Minute)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.unauthorizedAfterPost, f.landAfter = 1, 1<<30 })

	unitTest(t, url,
		resource.TestStep{
			Config:      bundleConfig(ca1),
			ExpectError: regexp.MustCompile(`saved as tainted`),
		},
		resource.TestStep{
			RefreshState:       true,
			ExpectNonEmptyPlan: true, // The tainted resource is replaced.
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
				func(*terraform.State) error {
					// Let the upload land so destroy removes it.
					f.set(func(f *fakeAPI) { f.landIn = 0 })

					return nil
				},
			),
		},
	)

	_, deletes := f.counts()
	require.Equal(t, 1, deletes)
	require.Nil(t, f.bundle)
}

// TestMTLSCABundleDeleteLeavesDifferentBundle covers another bundle uploaded
// after the refresh that preceded destroy: Delete sends no DELETE and leaves
// it in place.
func TestMTLSCABundleDeleteLeavesDifferentBundle(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	other, _ := mtlscabundles.NewTestCAPEM(t, "other")

	unitTest(t, url,
		resource.TestStep{Config: bundleConfig(ca1)},
		resource.TestStep{
			// The refresh sees ca1; Delete's GET sees the other bundle.
			PreConfig: func() { f.set(func(f *fakeAPI) { f.swapAfterGETs, f.swapTo = 2, other }) },
			Config:    bundleConfig(ca1),
			Destroy:   true,
		},
	)

	_, deletes := f.counts()
	require.Zero(t, deletes)
	require.Equal(t, other, f.bundle.CaBundle)
}

// TestMTLSCABundleRemovalTimeout covers a bundle still in place when the
// removal wait ends: destroy fails and keeps the resource.
func TestMTLSCABundleRemovalTimeout(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")

	unitTest(t, url,
		resource.TestStep{Config: bundleConfig(ca1)},
		resource.TestStep{
			PreConfig:   func() { f.set(func(f *fakeAPI) { f.removeAfter = 1 << 30 }) },
			Config:      bundleConfig(ca1),
			Destroy:     true,
			ExpectError: regexp.MustCompile(`(?s)Failed to wait for the removal.*timed out after .*state UPLOADED`),
		},
		resource.TestStep{
			// Let the final destroy finish.
			PreConfig: func() { f.set(func(f *fakeAPI) { f.removeIn, f.removeAfter = 1, 1 }) },
			Config:    bundleConfig(ca1),
		},
	)
}

func notTainted(s *terraform.State) error {
	rs, ok := s.RootModule().Resources[resourceAddress]
	if !ok || rs.Primary == nil {
		return fmt.Errorf("%s is not in state", resourceAddress)
	}

	if rs.Primary.Tainted {
		return fmt.Errorf("%s is still tainted", resourceAddress)
	}

	return nil
}

// Integration-test names for the database user that logs in with a client certificate.
const (
	mtlsUser        = "mtls_app"
	mtlsUserCN      = "mtls-app"
	mtlsUserSubject = "/CN=" + mtlsUserCN
)

// mtlsIntegrationConfig is a cluster with a CA bundle, followed by extra HCL.
// Go's %q escapes are valid HCL escapes, and PEM has no ${ or %{ sequences.
func mtlsIntegrationConfig(caBundle string, extra ...string) string {
	cfg := withoutOutputs(examples.ClustersResource) + fmt.Sprintf(`
resource "singlestoredb_mtls_ca_bundle" "this" {
  cluster_id = singlestoredb_cluster.this.id
  ca_bundle  = %q
}
`, caBundle)
	for _, e := range extra {
		cfg += e
	}

	return cfg
}

// withoutOutputs drops output blocks. An import step runs in a separate
// working directory with only the imported resource, so outputs that refer to
// the cluster are null and the test harness fails to read the state.
func withoutOutputs(cfg string) string {
	file, diags := hclwrite.ParseConfig([]byte(cfg), "", hcl.InitialPos)
	if diags.HasErrors() {
		panic(diags)
	}

	for _, block := range file.Body().Blocks() {
		if block.Type() == "output" {
			file.Body().RemoveBlock(block)
		}
	}

	return string(file.Bytes())
}

// mtlsUserHCL creates, as admin, a user with no password that can log in only
// with a client certificate issued by the bundle's CA for mtlsUserSubject.
var mtlsUserHCL = fmt.Sprintf(`
resource "singlestoredb_sql_execute" "mtls_user" {
  depends_on = [singlestoredb_mtls_ca_bundle.this]

  endpoint = singlestoredb_cluster.this.endpoint
  username = "admin"
  password = singlestoredb_cluster.this.admin_password

  execute = "CREATE USER '%[1]s'@'%%' REQUIRE SUBJECT '%[2]s'"
  revert  = "DROP USER '%[1]s'@'%%'"
  query   = "SELECT user FROM information_schema.users WHERE user = '%[1]s'"
}
`, mtlsUser, mtlsUserSubject)

// TestMTLSCABundleResourceIntegration uploads, imports, and replaces a bundle
// on a new cluster, then logs in as a user that requires a client certificate
// issued by the bundle's CA.
func TestMTLSCABundleResourceIntegration(t *testing.T) {
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "integration-ca-1")
	ca2, ca2Key := mtlscabundles.NewTestCAPEM(t, "integration-ca-2")
	clientCert, clientKey := mtlscabundles.NewTestClientPEM(t, ca2, ca2Key, mtlsUserCN)

	testutil.IntegrationTest(t, testutil.IntegrationTestConfig{
		APIKey: os.Getenv(providerconfig.EnvTestAPIKey),
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: mtlsIntegrationConfig(ca1),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair(resourceAddress, "cluster_id", "singlestoredb_cluster.this", "id"),
					resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
				),
			},
			{
				ResourceName:      resourceAddress,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				Config: mtlsIntegrationConfig(ca2),
				Check:  resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca2),
			},
			{
				Config: mtlsIntegrationConfig(ca2, mtlsUserHCL),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("singlestoredb_sql_execute.mtls_user", "query_results.#", "1"),
					mtlsClientCanConnect("singlestoredb_cluster.this", clientCert, clientKey),
				),
			},
		},
	})
}

// mtlsClientCanConnect logs in as mtlsUser with the client certificate and runs SELECT 1.
// The cluster can take a minute to enforce a bundle after the upload is reported.
// A TLS login without that certificate must be rejected.
func mtlsClientCanConnect(clusterResource, certPEM, keyPEM string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[clusterResource]
		if !ok || rs.Primary == nil {
			return fmt.Errorf("resource %s not in state", clusterResource)
		}

		endpoint := rs.Primary.Attributes["endpoint"]
		if endpoint == "" {
			return fmt.Errorf("endpoint was empty")
		}

		pair, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
		if err != nil {
			return fmt.Errorf("parse client certificate: %w", err)
		}

		withCert := mysqlConfig(endpoint, &tls.Config{
			Certificates: []tls.Certificate{pair},
			MinVersion:   tls.VersionTLS12,
		})
		wait := backoff.NewExponentialBackOff()
		wait.MaxElapsedTime = 2 * time.Minute
		if err := backoff.Retry(func() error { return selectOne(withCert) }, wait); err != nil {
			return fmt.Errorf("login with the client certificate: %w", err)
		}

		withoutCert := mysqlConfig(endpoint, &tls.Config{MinVersion: tls.VersionTLS12})
		if err := selectOne(withoutCert); err == nil {
			return fmt.Errorf("login without a client certificate succeeded")
		}

		return nil
	}
}

func mysqlConfig(endpoint string, tlsConfig *tls.Config) *mysql.Config {
	cfg := mysql.NewConfig()
	cfg.User = mtlsUser
	cfg.Net = "tcp"
	cfg.Addr = endpoint
	cfg.Timeout = 10 * time.Second
	cfg.TLS = tlsConfig

	return cfg
}

func selectOne(cfg *mysql.Config) error {
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return err
	}

	db := sql.OpenDB(connector)
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var one int
	if err := db.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return err
	}

	if one != 1 {
		return fmt.Errorf("SELECT 1 returned %d", one)
	}

	return nil
}
