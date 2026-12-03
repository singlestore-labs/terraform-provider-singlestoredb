package mtlscabundles_test

import (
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
	// acceptThenFailPost makes the next POST land the bundle but answer 500,
	// so the HTTP client retries it and gets 409.
	acceptThenFailPost bool
	// otherBundleOnPost makes the next POST find this bundle already in place.
	otherBundleOnPost string
	// deleteNotFoundOnce makes the next DELETE answer 404 without acting.
	deleteNotFoundOnce bool
	// notFoundGETs makes the next GETs answer 404 whatever is in place.
	notFoundGETs int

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
		if f.deleteNotFoundOnce {
			f.deleteNotFoundOnce = false
			w.WriteHeader(http.StatusNotFound)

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

func (f *fakeAPI) get(w http.ResponseWriter) {
	if f.unauthorizedGETs > 0 {
		f.unauthorizedGETs--
		w.WriteHeader(http.StatusUnauthorized)

		return
	}

	if f.notFoundGETs > 0 {
		f.notFoundGETs--
		w.WriteHeader(http.StatusNotFound)

		return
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

	if f.acceptThenFailPost {
		f.acceptThenFailPost = false
		f.bundle = &management.CABundle{State: management.CABundleStateUPLOADED, CaBundle: upload.CaBundle}
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	if f.otherBundleOnPost != "" {
		f.bundle = &management.CABundle{State: management.CABundleStateUPLOADED, CaBundle: f.otherBundleOnPost}
		f.otherBundleOnPost = ""
	}

	if f.bundle != nil && f.bundle.CaBundle != "" {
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
				resource.TestCheckResourceAttr(resourceAddress, "state", "UPLOADED"),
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
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca2),
				resource.TestCheckResourceAttr(resourceAddress, "state", "UPLOADED"),
			),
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
	f.set(func(f *fakeAPI) {
		f.bundle = &management.CABundle{State: management.CABundleStateUPLOADED, CaBundle: ca1}
	})

	unitTest(t, url, resource.TestStep{
		Config:      bundleConfig(ca1),
		ExpectError: regexp.MustCompile(`(?s)already has an mTLS CA bundle.*terraform import`),
	})

	posts, _ := f.counts()
	require.Zero(t, posts)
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

// TestMTLSCABundlePendingWithoutBundle checks that Read keeps a PENDING
// resource, with the intended bundle, while no bundle is in place, and that
// the plan replaces it even if the resource was untainted.
func TestMTLSCABundlePendingWithoutBundle(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) {
		f.landAfter = 1 << 30 // The upload never lands.
		f.unauthorizedAfterPost = 1
	})

	unitTest(t, url,
		resource.TestStep{
			Config:      bundleConfig(ca1),
			ExpectError: regexp.MustCompile(`recorded the bundle as PENDING`),
		},
		resource.TestStep{
			RefreshState:       true,
			ExpectNonEmptyPlan: true,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(resourceAddress, "state", "PENDING"),
				resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
			),
		},
		resource.TestStep{
			// Let the replacement finish so the test can destroy it.
			PreConfig: func() { f.set(func(f *fakeAPI) { f.inFlight, f.landAfter = nil, 2 }) },
			Config:    bundleConfig(ca1),
		},
	)
}

// TestMTLSCABundleRetriedPostConflict covers a POST that is accepted but
// answers 500: the HTTP client retries it, and the retry gets 409 because the
// first attempt landed. Create adopts its own bundle instead of failing.
func TestMTLSCABundleRetriedPostConflict(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.acceptThenFailPost = true })

	unitTest(t, url, resource.TestStep{
		Config: bundleConfig(ca1),
		Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
			resource.TestCheckResourceAttr(resourceAddress, "state", "UPLOADED"),
		),
	})

	posts, _ := f.counts()
	require.Equal(t, 2, posts, "the HTTP client retried the POST")
}

func TestMTLSCABundleConflictWithAnotherBundle(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	other, _ := mtlscabundles.NewTestCAPEM(t, "other")
	f.set(func(f *fakeAPI) { f.otherBundleOnPost = other })

	unitTest(t, url, resource.TestStep{
		Config:      bundleConfig(ca1),
		ExpectError: regexp.MustCompile(`(?s)already has an mTLS CA bundle.*terraform import`),
	})

	_, deletes := f.counts()
	require.Zero(t, deletes, "nothing was recorded, so the other bundle is left alone")
}

func TestMTLSCABundleUploadErrorIsNotRecorded(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) { f.uploadFails = true })

	unitTest(t, url, resource.TestStep{
		Config:      bundleConfig(ca1),
		ExpectError: regexp.MustCompile(`(?s)uploading the CA bundle for cluster .*failed: invalid certificate`),
	})

	_, deletes := f.counts()
	require.Zero(t, deletes, "nothing was recorded, so destroy has nothing to delete")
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

func TestMTLSCABundleRemovedOutsideTerraform(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")

	unitTest(t, url,
		resource.TestStep{Config: bundleConfig(ca1)},
		resource.TestStep{
			PreConfig:          func() { f.set(func(f *fakeAPI) { f.bundle = nil }) },
			Config:             bundleConfig(ca1),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
		resource.TestStep{
			// A failed upload leaves ERROR with nothing in place.
			PreConfig: func() {
				f.set(func(f *fakeAPI) { f.bundle = &management.CABundle{State: management.CABundleStateERROR} })
			},
			Config:             bundleConfig(ca1),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
	)
}

func TestMTLSCABundleFailedRemovalKeepsResource(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")

	unitTest(t, url,
		resource.TestStep{Config: bundleConfig(ca1)},
		resource.TestStep{
			PreConfig: func() {
				f.set(func(f *fakeAPI) {
					f.bundle = &management.CABundle{State: management.CABundleStateERROR, CaBundle: ca1, ErrorMessage: ptr("removal failed")}
				})
			},
			RefreshState: true,
			Check:        resource.TestCheckResourceAttr(resourceAddress, "state", "ERROR"),
		},
		resource.TestStep{
			PreConfig: func() {
				f.set(func(f *fakeAPI) { f.bundle.State = management.CABundleStateUPLOADED })
			},
			RefreshState: true,
			Check:        resource.TestCheckResourceAttr(resourceAddress, "state", "UPLOADED"),
		},
	)
}

// TestMTLSCABundleReplaceFromErrorState replaces a resource whose stored state
// is ERROR without a taint. state uses UseStateForUnknown; a replacement must
// still plan it as unknown, or Terraform would reject the UPLOADED result.
func TestMTLSCABundleReplaceFromErrorState(t *testing.T) {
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
			RefreshState: true,
			Check:        resource.TestCheckResourceAttr(resourceAddress, "state", "ERROR"),
		},
		resource.TestStep{
			// Refresh still reads ERROR, so the replacement is planned from it.
			Config: bundleConfig(ca2),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca2),
				resource.TestCheckResourceAttr(resourceAddress, "state", "UPLOADED"),
			),
		},
	)
}

// TestMTLSCABundleDeleteNotFound covers DELETE answering 404, which the API
// documents as a missing or terminated cluster. While the bundle is still in
// place, the next poll sends DELETE again.
func TestMTLSCABundleDeleteNotFound(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")

	unitTest(t, url,
		resource.TestStep{Config: bundleConfig(ca1)},
		resource.TestStep{
			PreConfig: func() { f.set(func(f *fakeAPI) { f.deleteNotFoundOnce = true }) },
			Config:    bundleConfig(ca1),
			Destroy:   true,
		},
	)

	_, deletes := f.counts()
	require.Equal(t, 2, deletes, "the 404 DELETE, then one that removed the bundle")
	require.Nil(t, f.bundle)
}

// TestMTLSCABundleUnconfirmedUpload covers an upload the wait could not
// confirm: the resource is stored as PENDING and tainted, Read keeps it while
// the bundle is absent, and Delete waits for the upload to land and removes
// it before the replacement is uploaded.
func TestMTLSCABundleUnconfirmedUpload(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) {
		// Enough GETs that the upload lands during the Delete wait, after the
		// refreshes that precede it.
		f.landAfter = 8
		f.unauthorizedAfterPost = 1
	})

	unitTest(t, url,
		resource.TestStep{
			Config:      bundleConfig(ca1),
			ExpectError: regexp.MustCompile(`(?s)authentication or authorization failure.*recorded the bundle as PENDING`),
		},
		resource.TestStep{
			Config: bundleConfig(ca1),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(resourceAddress, "state", "UPLOADED"),
				resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
				notTainted,
				func(*terraform.State) error {
					posts, deletes := f.counts()
					require.Equal(t, 2, posts, "the tainted resource is replaced")
					require.Equal(t, 1, deletes, "no DELETE until the late upload landed")

					return nil
				},
			),
		},
	)
}

// TestMTLSCABundleUnconfirmedUploadNeverLands covers a PENDING upload that
// never lands: Delete confirms the absence through the late-upload window
// and sends no DELETE.
func TestMTLSCABundleUnconfirmedUploadNeverLands(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	f.set(func(f *fakeAPI) {
		f.landAfter = 1 << 30
		f.unauthorizedAfterPost = 1
	})

	unitTest(t, url,
		resource.TestStep{
			Config:      bundleConfig(ca1),
			ExpectError: regexp.MustCompile(`recorded the bundle as PENDING`),
		},
		resource.TestStep{
			PreConfig: func() { f.set(func(f *fakeAPI) { f.inFlight, f.landAfter = nil, 2 }) },
			Config:    bundleConfig(ca1),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(resourceAddress, "state", "UPLOADED"),
				func(*terraform.State) error {
					_, deletes := f.counts()
					require.Zero(t, deletes)
					require.Equal(t, ca1, f.bundle.CaBundle)

					return nil
				},
			),
		},
	)
}

// TestMTLSCABundleConflict covers another upload replacing the bundle outside
// Terraform: Read keeps the expected bundle in state, the plan is empty, and
// destroy fails without sending DELETE, leaving the other bundle in place.
func TestMTLSCABundleConflict(t *testing.T) {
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
			RefreshState: true,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
				resource.TestCheckResourceAttr(resourceAddress, "state", "UPLOADED"),
			),
		},
		resource.TestStep{Config: bundleConfig(ca1), PlanOnly: true},
		resource.TestStep{
			Config:      bundleConfig(ca1),
			Destroy:     true,
			ExpectError: regexp.MustCompile(`(?s)a different CA bundle is in place.*did not remove it`),
		},
		resource.TestStep{
			PreConfig: func() {
				_, deletes := f.counts()
				require.Zero(t, deletes)
				require.Equal(t, other, f.bundle.CaBundle)
				// The other bundle is removed outside Terraform, so destroy can finish.
				f.set(func(f *fakeAPI) { f.bundle = nil })
			},
			Config:             bundleConfig(ca1),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
	)
}

// TestMTLSCABundleConflictWhilePending covers another bundle appearing while
// an upload is PENDING: Read keeps the intended bundle, and the replacement
// fails in Delete without sending DELETE.
func TestMTLSCABundleConflictWhilePending(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")
	other, _ := mtlscabundles.NewTestCAPEM(t, "other")
	f.set(func(f *fakeAPI) {
		f.landAfter = 1 << 30
		f.unauthorizedAfterPost = 1
	})

	unitTest(t, url,
		resource.TestStep{
			Config:      bundleConfig(ca1),
			ExpectError: regexp.MustCompile(`recorded the bundle as PENDING`),
		},
		resource.TestStep{
			PreConfig: func() {
				f.set(func(f *fakeAPI) {
					f.inFlight = nil
					f.bundle = &management.CABundle{State: management.CABundleStateUPLOADED, CaBundle: other}
				})
			},
			Config:      bundleConfig(ca1),
			ExpectError: regexp.MustCompile(`(?s)a different CA bundle is in place.*did not remove it`),
		},
		resource.TestStep{
			PreConfig: func() {
				_, deletes := f.counts()
				require.Zero(t, deletes)
				require.Equal(t, other, f.bundle.CaBundle)
				f.set(func(f *fakeAPI) { f.bundle, f.landAfter = nil, 2 })
			},
			RefreshState:       true,
			ExpectNonEmptyPlan: true,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(resourceAddress, "state", "PENDING"),
				resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
			),
		},
	)
}

// TestMTLSCABundleTransientNotFound checks that Read confirms an absence
// before dropping a confirmed bundle: one 404 does not upload it again.
func TestMTLSCABundleTransientNotFound(t *testing.T) {
	f, url := startFake(t)
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "ca-1")

	unitTest(t, url,
		resource.TestStep{Config: bundleConfig(ca1)},
		resource.TestStep{
			PreConfig: func() { f.set(func(f *fakeAPI) { f.notFoundGETs = 2 }) },
			Config:    bundleConfig(ca1),
			PlanOnly:  true,
		},
	)

	posts, _ := f.counts()
	require.Equal(t, 1, posts)
}

func notTainted(s *terraform.State) error {
	if s.RootModule().Resources[resourceAddress].Primary.Tainted {
		return fmt.Errorf("%s is still tainted", resourceAddress)
	}

	return nil
}

// Integration-test names for the database user that requires a client certificate.
const (
	mtlsUser        = "mtls_app"
	mtlsUserSubject = "/CN=mtls-app"
	// A client presents the certificate together with this password.
	mtlsUserPassword = "MtlsApp-Passw0rd!"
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

// mtlsUserHCL creates, as admin, a user that requires a client certificate
// issued by the bundle's CA with subject mtlsUserSubject.
var mtlsUserHCL = fmt.Sprintf(`
resource "singlestoredb_sql_execute" "mtls_user" {
  depends_on = [singlestoredb_mtls_ca_bundle.this]

  endpoint = singlestoredb_cluster.this.endpoint
  username = "admin"
  password = singlestoredb_cluster.this.admin_password

  execute = "CREATE USER '%[1]s'@'%%' IDENTIFIED BY '%[2]s' REQUIRE SUBJECT '%[3]s'"
  revert  = "DROP USER '%[1]s'@'%%'"
  query   = "SELECT user FROM information_schema.users WHERE user = '%[1]s'"
}
`, mtlsUser, mtlsUserPassword, mtlsUserSubject)

// TestMTLSCABundleResourceIntegration uploads, imports, and replaces a bundle
// on a new cluster, then creates a user that requires a client certificate
// issued by the bundle's CA.
func TestMTLSCABundleResourceIntegration(t *testing.T) {
	ca1, _ := mtlscabundles.NewTestCAPEM(t, "integration-ca-1")
	ca2, _ := mtlscabundles.NewTestCAPEM(t, "integration-ca-2")

	testutil.IntegrationTest(t, testutil.IntegrationTestConfig{
		APIKey: os.Getenv(providerconfig.EnvTestAPIKey),
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: mtlsIntegrationConfig(ca1),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair(resourceAddress, "cluster_id", "singlestoredb_cluster.this", "id"),
					resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca1),
					resource.TestCheckResourceAttr(resourceAddress, "state", "UPLOADED"),
				),
			},
			{
				ResourceName:      resourceAddress,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				Config: mtlsIntegrationConfig(ca2),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceAddress, "ca_bundle", ca2),
					resource.TestCheckResourceAttr(resourceAddress, "state", "UPLOADED"),
				),
			},
			{
				Config: mtlsIntegrationConfig(ca2, mtlsUserHCL),
				Check:  resource.TestCheckResourceAttr("singlestoredb_sql_execute.mtls_user", "query_results.#", "1"),
			},
		},
	})
}
