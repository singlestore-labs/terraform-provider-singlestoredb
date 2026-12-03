package mtlscabundles

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
	"github.com/stretchr/testify/require"
)

var testClusterID = uuid.MustParse("3ca3d359-021d-45ed-86cb-38b8d14ac507")

func ok200(state management.CABundleState, bundle string, msg ...string) observation {
	b := &management.CABundle{State: state, CaBundle: bundle}
	if len(msg) > 0 {
		b.ErrorMessage = util.Ptr(msg[0])
	}

	return observation{status: http.StatusOK, bundle: b}
}

var (
	noBundle    = observation{status: http.StatusNotFound}
	clusterGone = observation{status: http.StatusNotFound, clusterGone: true}
	transient   = observation{err: errors.New("connection reset")}
	serverError = observation{status: http.StatusInternalServerError}
	noJSON      = observation{status: http.StatusOK}
)

type step struct {
	at   time.Duration // since POST or DELETE
	obs  observation
	want outcome
	err  string
}

func runSteps(t *testing.T, decide func(observation, time.Time) decision, start time.Time, steps []step) {
	t.Helper()

	for i, s := range steps {
		d := decide(s.obs, start.Add(s.at))
		require.Equalf(t, s.want, d.outcome, "step %d (%s): %v", i, s.obs, d.err)
		if s.err != "" {
			require.ErrorContainsf(t, d.err, s.err, "step %d", i)
		}
	}
}

func TestUploadTrackerDecide(t *testing.T) {
	const want = "bundle-A"
	start := time.Now()
	sec := time.Second

	tests := []struct {
		name     string
		hadError bool
		steps    []step
	}{
		{
			name: "404 while uploading, then stable match",
			steps: []step{
				{0, noBundle, keepPolling, ""},
				{10 * sec, ok200(management.CABundleStateUPLOADED, want), keepPolling, ""},
				{15 * sec, ok200(management.CABundleStateUPLOADED, want), keepPolling, ""},
				{20 * sec, ok200(management.CABundleStateUPLOADED, want), succeeded, ""},
			},
		},
		{
			name: "a non-matching reading resets the streak",
			steps: []step{
				{0, ok200(management.CABundleStateUPLOADED, want), keepPolling, ""},
				{5 * sec, ok200(management.CABundleStateUPLOADED, want), keepPolling, ""},
				{10 * sec, serverError, keepPolling, ""},
				{15 * sec, ok200(management.CABundleStateUPLOADED, want), keepPolling, ""},
				{20 * sec, ok200(management.CABundleStatePENDING, ""), keepPolling, ""},
				{25 * sec, ok200(management.CABundleStateUPLOADED, want), keepPolling, ""},
				{30 * sec, ok200(management.CABundleStateUPLOADED, want), keepPolling, ""},
				{35 * sec, ok200(management.CABundleStateUPLOADED, want), succeeded, ""},
			},
		},
		{
			name: "transient errors and non-JSON bodies keep polling",
			steps: []step{
				{0, transient, keepPolling, ""},
				{5 * sec, serverError, keepPolling, ""},
				{10 * sec, noJSON, keepPolling, ""},
				{15 * sec, observation{status: http.StatusTooManyRequests}, keepPolling, ""},
			},
		},
		{
			name:  "401 stops",
			steps: []step{{0, observation{status: http.StatusUnauthorized}, failed, "authentication"}},
		},
		{
			name:  "403 stops",
			steps: []step{{0, observation{status: http.StatusForbidden}, failed, "authentication"}},
		},
		{
			name:  "cluster deleted stops",
			steps: []step{{0, clusterGone, failed, "deleted or terminated"}},
		},
		{
			// A confirmed upload may still land after the other one; the
			// upload timeout bounds the wait.
			name: "another bundle in place: a confirmed upload keeps waiting",
			steps: []step{
				{0, ok200(management.CABundleStateUPLOADED, "bundle-B"), keepPolling, ""},
				{3 * uploadSettle, ok200(management.CABundleStateUPLOADED, "bundle-B"), keepPolling, ""},
			},
		},
		{
			name: "a transient other bundle before ours lands",
			steps: []step{
				{0, ok200(management.CABundleStateUPLOADED, "bundle-B"), keepPolling, ""},
				{5 * sec, ok200(management.CABundleStateUPLOADED, want), keepPolling, ""},
				{10 * sec, ok200(management.CABundleStateUPLOADED, want), keepPolling, ""},
				{15 * sec, ok200(management.CABundleStateUPLOADED, want), succeeded, ""},
			},
		},
		{
			name:  "ERROR without an earlier ERROR stops",
			steps: []step{{5 * sec, ok200(management.CABundleStateERROR, "", "bad cert"), failed, "failed: bad cert"}},
		},
		{
			// ERROR sticks until an upload completes, so it says nothing about
			// a confirmed upload that is still in progress.
			name:     "ERROR with an earlier ERROR: a confirmed upload keeps waiting",
			hadError: true,
			steps: []step{
				{0, ok200(management.CABundleStateERROR, "", "old failure"), keepPolling, ""},
				{3 * uploadSettle, ok200(management.CABundleStateERROR, "", "old failure"), keepPolling, ""},
			},
		},
		{
			name:     "earlier ERROR replaced by our upload",
			hadError: true,
			steps: []step{
				{0, ok200(management.CABundleStateERROR, "", "old failure"), keepPolling, ""},
				{30 * sec, ok200(management.CABundleStateUPLOADED, want), keepPolling, ""},
				{35 * sec, ok200(management.CABundleStateUPLOADED, want), keepPolling, ""},
				{40 * sec, ok200(management.CABundleStateUPLOADED, want), succeeded, ""},
			},
		},
		{
			name: "unknown state keeps polling",
			steps: []step{
				{0, ok200("SOMETHING_NEW", want), keepPolling, ""},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := &uploadTracker{id: testClusterID, want: want, threshold: 3, hadError: tt.hadError, posted: start}
			runSteps(t, u.decide, start, tt.steps)
		})
	}
}

func TestUploadTrackerMatchesNormalizedEcho(t *testing.T) {
	ca, _ := newTestCAPEM(t, "ca")
	u := &uploadTracker{id: testClusterID, want: ca, threshold: 1, posted: time.Now()}
	d := u.decide(ok200(management.CABundleStateUPLOADED, strings.ReplaceAll(ca, "\n", "\r\n")), time.Now())
	require.Equal(t, succeeded, d.outcome)
}

func TestRemovalTrackerDecide(t *testing.T) {
	start := time.Now()
	sec := time.Second
	ours := ok200(management.CABundleStateUPLOADED, "bundle-A")
	other := ok200(management.CABundleStateUPLOADED, "bundle-B")

	tests := []struct {
		name    string
		pending bool
		steps   []step
	}{
		{
			name: "DELETE once, old bundle while removing, then stable 404",
			steps: []step{
				{0, ours, sendDelete, ""},
				{20 * sec, ours, keepPolling, ""},
				{25 * sec, noBundle, keepPolling, ""},
				{30 * sec, noBundle, keepPolling, ""},
				{35 * sec, noBundle, succeeded, ""},
			},
		},
		{
			// Elapsed time alone is no reason to send DELETE again.
			name: "a bundle still in place long after the DELETE gets no second DELETE",
			steps: []step{
				{0, ours, sendDelete, ""},
				{3 * uploadSettle, ours, keepPolling, ""},
			},
		},
		{
			name: "nothing in place: no DELETE",
			steps: []step{
				{0, noBundle, keepPolling, ""},
				{5 * sec, noBundle, keepPolling, ""},
				{10 * sec, noBundle, succeeded, ""},
			},
		},
		{
			// 404, 404, 503, 404 is not three consecutive absences.
			name: "unreadable polls reset the absence",
			steps: []step{
				{0, noBundle, keepPolling, ""},
				{5 * sec, noBundle, keepPolling, ""},
				{10 * sec, serverError, keepPolling, ""},
				{15 * sec, noBundle, keepPolling, ""},
				{20 * sec, transient, keepPolling, ""},
				{25 * sec, noJSON, keepPolling, ""},
				{30 * sec, noBundle, keepPolling, ""},
				{35 * sec, noBundle, keepPolling, ""},
				{40 * sec, noBundle, succeeded, ""},
			},
		},
		{
			name:  "cluster deleted means the bundle is gone",
			steps: []step{{0, clusterGone, succeeded, ""}},
		},
		{
			name: "ERROR from a failed upload means nothing is in place",
			steps: []step{
				{0, ok200(management.CABundleStateERROR, "", "upload failed"), keepPolling, ""},
				{5 * sec, ok200(management.CABundleStateERROR, "", "upload failed"), keepPolling, ""},
				{10 * sec, noBundle, succeeded, ""},
			},
		},
		{
			name: "another bundle in place: no DELETE",
			steps: []step{
				{0, other, failed, "a different CA bundle is in place"},
			},
		},
		{
			name: "the same certificates spelled differently are ours",
			steps: []step{
				{0, ok200(management.CABundleStateUPLOADED, "bundle-A"), sendDelete, ""},
			},
		},
		{
			name: "ERROR with the bundle in place after the DELETE stops",
			steps: []step{
				{0, ours, sendDelete, ""},
				{25 * sec, ok200(management.CABundleStateERROR, "bundle-A", "removal failed"), failed, "still in place"},
			},
		},
		{
			name: "ERROR from an earlier failed removal: DELETE, then wait for it to clear",
			steps: []step{
				{0, ok200(management.CABundleStateERROR, "bundle-A", "old"), sendDelete, ""},
				{5 * sec, ok200(management.CABundleStateERROR, "bundle-A", "old"), keepPolling, ""},
				{30 * sec, noBundle, keepPolling, ""},
				{35 * sec, noBundle, keepPolling, ""},
				{40 * sec, noBundle, succeeded, ""},
			},
		},
		{
			name: "persistent ERROR from an earlier failed removal stops after the settle window",
			steps: []step{
				{0, ok200(management.CABundleStateERROR, "bundle-A", "old"), sendDelete, ""},
				{uploadSettle, ok200(management.CABundleStateERROR, "bundle-A", "old"), failed, "may be from a removal before this one"},
			},
		},
		{
			name:    "PENDING: the upload lands late and is deleted",
			pending: true,
			steps: []step{
				{0, noBundle, keepPolling, ""},
				{5 * sec, noBundle, keepPolling, ""},
				{10 * sec, noBundle, keepPolling, ""},
				{40 * sec, ours, sendDelete, ""},
				{45 * sec, ours, keepPolling, ""},
				{70 * sec, noBundle, keepPolling, ""},
				{75 * sec, noBundle, keepPolling, ""},
				{80 * sec, noBundle, keepPolling, ""},
				// Another accepted attempt can still land within the window.
				{uploadSettle, noBundle, succeeded, ""},
			},
		},
		{
			name:    "PENDING: absence confirmed without the upload landing sends no DELETE",
			pending: true,
			steps: []step{
				{0, noBundle, keepPolling, ""},
				{5 * sec, noBundle, keepPolling, ""},
				{10 * sec, noBundle, keepPolling, ""},
				{uploadSettle, noBundle, succeeded, ""},
			},
		},
		{
			// A retried POST can leave two accepted uploads; the window is
			// fixed at the start, so the second is caught.
			name:    "PENDING: two late uploads are both deleted",
			pending: true,
			steps: []step{
				{0, noBundle, keepPolling, ""},
				{30 * sec, ours, sendDelete, ""},
				{55 * sec, noBundle, keepPolling, ""},
				{60 * sec, noBundle, keepPolling, ""},
				{65 * sec, noBundle, keepPolling, ""},
				{70 * sec, ours, sendDelete, ""},
				{95 * sec, noBundle, keepPolling, ""},
				{100 * sec, noBundle, keepPolling, ""},
				{uploadSettle, noBundle, succeeded, ""},
			},
		},
		{
			name:    "PENDING: another bundle appears after ours was deleted",
			pending: true,
			steps: []step{
				{0, noBundle, keepPolling, ""},
				{30 * sec, ours, sendDelete, ""},
				{55 * sec, noBundle, keepPolling, ""},
				{60 * sec, other, failed, "a different CA bundle is in place"},
			},
		},
		{
			name:  "401 stops",
			steps: []step{{0, observation{status: http.StatusUnauthorized}, failed, "authentication"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &removalTracker{id: testClusterID, want: "bundle-A", threshold: 3}
			if tt.pending {
				r.settleUntil = start.Add(uploadSettle)
			}
			runSteps(t, r.decide, start, tt.steps)
		})
	}
}

// TestRemovalTrackerDeleteFailed checks that a failed DELETE is sent again
// on the next reading of the bundle.
func TestRemovalTrackerDeleteFailed(t *testing.T) {
	start := time.Now()
	ours := ok200(management.CABundleStateUPLOADED, "bundle-A")
	r := &removalTracker{id: testClusterID, want: "bundle-A", threshold: 3}

	require.Equal(t, sendDelete, r.decide(ours, start).outcome)
	r.deleteFailed()
	require.Equal(t, sendDelete, r.decide(ours, start.Add(time.Second)).outcome)
	require.Equal(t, keepPolling, r.decide(ours, start.Add(2*time.Second)).outcome)
}

func TestAbsenceTrackerDecide(t *testing.T) {
	sec := time.Second
	tests := []struct {
		name  string
		steps []step
	}{
		{
			name: "stable absence",
			steps: []step{
				{0, noBundle, keepPolling, ""},
				{5 * sec, ok200(management.CABundleStateERROR, "", "upload failed"), keepPolling, ""},
				{10 * sec, noBundle, succeeded, ""},
			},
		},
		{
			name: "404, 404, 503, 404 does not confirm the absence",
			steps: []step{
				{0, noBundle, keepPolling, ""},
				{5 * sec, noBundle, keepPolling, ""},
				{10 * sec, serverError, keepPolling, ""},
				{15 * sec, noBundle, keepPolling, ""},
			},
		},
		{
			name: "the bundle is back",
			steps: []step{
				{0, noBundle, keepPolling, ""},
				{5 * sec, ok200(management.CABundleStateUPLOADED, "bundle-A"), succeeded, ""},
			},
		},
		{
			name:  "cluster deleted",
			steps: []step{{0, clusterGone, succeeded, ""}},
		},
		{
			name:  "401 stops",
			steps: []step{{0, observation{status: http.StatusUnauthorized}, failed, "authentication"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &absenceTracker{threshold: 3}
			runSteps(t, a.decide, time.Now(), tt.steps)
		})
	}
}

func TestPoll(t *testing.T) {
	defer setPollInterval(time.Millisecond)()

	t.Run("succeeds", func(t *testing.T) {
		n := 0
		last, err := poll(t.Context(), time.Second,
			func(context.Context) observation {
				n++

				return noBundle
			},
			func(observation, time.Time) decision {
				if n == 3 {
					return decision{outcome: succeeded}
				}

				return decision{outcome: keepPolling}
			}, nil, time.Now)
		require.NoError(t, err)
		require.Equal(t, noBundle, last)
	})

	t.Run("fails with the decision error", func(t *testing.T) {
		_, err := poll(t.Context(), time.Second,
			func(context.Context) observation { return noBundle },
			func(observation, time.Time) decision { return decision{outcome: failed, err: errors.New("boom")} },
			nil, time.Now)
		require.EqualError(t, err, "boom")
	})

	t.Run("times out with the last observation", func(t *testing.T) {
		_, err := poll(t.Context(), 20*time.Millisecond,
			func(context.Context) observation { return ok200(management.CABundleStatePENDING, "") },
			func(observation, time.Time) decision { return decision{outcome: keepPolling} },
			nil, time.Now)
		require.ErrorContains(t, err, "timed out after 20ms; last observed: HTTP 200, state PENDING")
	})

	t.Run("a request cut off by the deadline does not replace the last observation", func(t *testing.T) {
		n := 0
		_, err := poll(t.Context(), 50*time.Millisecond,
			func(ctx context.Context) observation {
				n++
				if n == 1 {
					return noBundle
				}
				<-ctx.Done()

				return observation{err: ctx.Err()}
			},
			func(observation, time.Time) decision { return decision{outcome: keepPolling} },
			nil, time.Now)
		require.ErrorContains(t, err, "last observed: HTTP 404, no CA bundle")
	})

	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		_, err := poll(ctx, time.Minute,
			func(context.Context) observation {
				cancel()

				return noBundle
			},
			func(observation, time.Time) decision { return decision{outcome: keepPolling} },
			nil, time.Now)
		require.ErrorContains(t, err, "canceled")
	})

	t.Run("sends DELETE", func(t *testing.T) {
		resent := 0
		n := 0
		_, err := poll(t.Context(), time.Second,
			func(context.Context) observation {
				n++

				return noBundle
			},
			func(observation, time.Time) decision {
				switch n {
				case 1:
					return decision{outcome: sendDelete}
				case 2:
					return decision{outcome: succeeded}
				}

				return decision{outcome: keepPolling}
			},
			func(context.Context) (int, error) {
				resent++

				return http.StatusNoContent, nil
			}, time.Now)
		require.NoError(t, err)
		require.Equal(t, 1, resent)
	})

	t.Run("a DELETE that returns 403 stops the wait", func(t *testing.T) {
		resent := 0
		_, err := poll(t.Context(), time.Minute,
			func(context.Context) observation { return ok200(management.CABundleStateUPLOADED, "bundle-A") },
			func(observation, time.Time) decision { return decision{outcome: sendDelete} },
			func(context.Context) (int, error) {
				resent++

				return http.StatusForbidden, errors.New("forbidden")
			}, time.Now)
		require.ErrorContains(t, err, "sending DELETE: status code Forbidden; authentication or authorization failure")
		require.Equal(t, 1, resent, "no further DELETE after an authorization failure")
	})

	t.Run("a transient DELETE failure keeps polling and is reported on timeout", func(t *testing.T) {
		_, err := poll(t.Context(), 20*time.Millisecond,
			func(context.Context) observation { return ok200(management.CABundleStateUPLOADED, "bundle-A") },
			func(observation, time.Time) decision { return decision{outcome: sendDelete} },
			func(context.Context) (int, error) { return 0, errors.New("connection reset") }, time.Now)
		require.ErrorContains(t, err, "timed out")
	})
}

func TestObserverClusterGone(t *testing.T) {
	clusterStatus := http.StatusNotFound
	clusterBody := ""
	lookups := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/clusters/" + testClusterID.String() + "/caBundle":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("not found"))
		case "/v2/clusters/" + testClusterID.String():
			lookups++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(clusterStatus)
			_, _ = w.Write([]byte(clusterBody))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)

	c, err := management.NewClientWithResponses(server.URL)
	require.NoError(t, err)

	now := time.Now()
	o := newObserver(c, testClusterID)
	o.now = func() time.Time { return now }
	// observeAfter advances the clock by d, then polls.
	observeAfter := func(d time.Duration) observation {
		now = now.Add(d)

		return o.observe(t.Context())
	}

	require.False(t, observeAfter(0).clusterGone, "a 404 cluster gets a grace period")
	require.Equal(t, 1, lookups)

	require.False(t, observeAfter(time.Second).clusterGone)
	require.False(t, observeAfter(time.Second).clusterGone)
	require.Equal(t, 1, lookups, "lookups are spaced by clusterLookupInterval")

	require.True(t, observeAfter(clusterNotFoundGrace).clusterGone)
	require.Equal(t, 2, lookups)
	require.True(t, observeAfter(time.Second).clusterGone, "the last lookup's result is reused between lookups")

	clusterStatus = http.StatusOK
	clusterBody = `{"clusterID":"` + testClusterID.String() + `","name":"c","state":"ACTIVE"}`
	require.False(t, observeAfter(clusterLookupInterval).clusterGone, "the cluster exists, so the 404 means no bundle")

	clusterStatus = http.StatusNotFound
	require.False(t, observeAfter(clusterLookupInterval).clusterGone, "the grace restarts after the cluster is found")

	clusterStatus = http.StatusOK
	clusterBody = `{"clusterID":"` + testClusterID.String() + `","name":"c","state":"TERMINATED"}`
	require.True(t, observeAfter(clusterLookupInterval).clusterGone)

	clusterBody = `{"clusterID":"` + testClusterID.String() + `","name":"c","state":"FAILED","terminatedAt":"2026-12-01T00:00:00Z"}`
	require.True(t, observeAfter(clusterLookupInterval).clusterGone)

	clusterStatus = http.StatusForbidden
	clusterBody = ""
	require.Equal(t, http.StatusForbidden, observeAfter(clusterLookupInterval).status, "the lookup's authorization failure stops the wait")
}

func TestObserverClusterLookupState(t *testing.T) {
	bundleStatus := http.StatusNotFound
	clusterStatus := http.StatusNotFound
	lookups := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/clusters/" + testClusterID.String() + "/caBundle":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(bundleStatus)
			if bundleStatus == http.StatusOK {
				_, _ = w.Write([]byte(`{"caBundle":"b","state":"UPLOADED"}`))
			}
		case "/v2/clusters/" + testClusterID.String():
			lookups++
			w.WriteHeader(clusterStatus)
		default:
			// t.Errorf, not require: this runs on the server's goroutine.
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)

	c, err := management.NewClientWithResponses(server.URL)
	require.NoError(t, err)

	now := time.Now()
	o := newObserver(c, testClusterID)
	o.now = func() time.Time { return now }
	observeAfter := func(d time.Duration) observation {
		now = now.Add(d)

		return o.observe(t.Context())
	}

	// A transient cluster 404, then the bundle is readable for longer than
	// the grace: the earlier 404 must not count once the bundle is gone.
	require.False(t, observeAfter(0).clusterGone)
	bundleStatus = http.StatusOK
	require.Equal(t, http.StatusOK, observeAfter(clusterNotFoundGrace+time.Second).status)
	bundleStatus = http.StatusNotFound
	require.False(t, observeAfter(time.Second).clusterGone, "the grace starts over after the cluster was proven to exist")

	// 5xx lookups do not restart the grace: a deleted cluster whose lookups
	// alternate between 404 and 503 is still reported gone.
	clusterStatus = http.StatusServiceUnavailable
	require.False(t, observeAfter(clusterLookupInterval).clusterGone)
	clusterStatus = http.StatusNotFound
	require.True(t, observeAfter(clusterLookupInterval).clusterGone, "the grace kept running through the 503")

	// Lookups are spaced by the interval whatever their outcome.
	clusterStatus = http.StatusServiceUnavailable
	_ = observeAfter(clusterLookupInterval)
	before := lookups
	_ = observeAfter(time.Second)
	require.Equal(t, before, lookups)
	require.True(t, observeAfter(time.Second).clusterGone, "a failed lookup keeps the last result")

	// A 200 without a JSON body (a proxy page) does not prove the cluster exists.
	clusterStatus = http.StatusOK
	require.True(t, observeAfter(clusterLookupInterval).clusterGone, "an unreadable 200 keeps the last result")
}

func TestObservationString(t *testing.T) {
	require.Equal(t, "HTTP 404, no CA bundle", noBundle.String())
	require.Equal(t, "HTTP 404, cluster deleted or terminated", clusterGone.String())
	require.Equal(t, "request failed: connection reset", transient.String())
	require.Equal(t, "HTTP 200 without a JSON CA bundle", noJSON.String())
	require.Equal(t, "HTTP 500 Internal Server Error", serverError.String())
	require.Equal(t, "HTTP 200, state ERROR, 0-byte bundle, error: bad", ok200(management.CABundleStateERROR, "", "bad").String())
}

// TestUploadTrackerFinalErrors pins which failures mean the upload will not
// land; Create records the resource only for the others.
func TestUploadTrackerFinalErrors(t *testing.T) {
	start := time.Now()
	isFinal := func(d decision) bool {
		var final finalUploadError

		return errors.As(d.err, &final)
	}
	newTracker := func(hadError bool) *uploadTracker {
		return &uploadTracker{id: testClusterID, want: "bundle-A", threshold: 3, hadError: hadError, posted: start}
	}

	require.True(t, isFinal(newTracker(false).decide(clusterGone, start)))
	require.True(t, isFinal(newTracker(false).decide(ok200(management.CABundleStateERROR, "", "bad"), start)))
	require.False(t, isFinal(newTracker(false).decide(observation{status: http.StatusUnauthorized}, start)))
}

func TestUploadTrackerUncertainSubmission(t *testing.T) {
	start := time.Now()
	u := &uploadTracker{id: testClusterID, want: "bundle-A", threshold: 2, posted: start, uncertain: errors.New("connection reset")}

	runSteps(t, u.decide, start, []step{
		{0, noBundle, keepPolling, ""},
		{time.Minute, noBundle, keepPolling, ""},
		{uploadSettle, noBundle, failed, "did not complete (connection reset), and the uploaded CA bundle did not appear within 2m0s; last observed: HTTP 404, no CA bundle"},
	})

	// Whatever is observed once the upload would have landed, it may still
	// land, so Create records it as PENDING rather than dropping it.
	for _, o := range []observation{
		noBundle,
		ok200(management.CABundleStateUPLOADED, "bundle-B"),
		ok200(management.CABundleStateERROR, "", "old failure"),
		serverError,
	} {
		u := &uploadTracker{id: testClusterID, want: "bundle-A", threshold: 2, hadError: true, posted: start, uncertain: errors.New("x")}
		d := u.decide(o, start.Add(uploadSettle))
		require.Equalf(t, failed, d.outcome, "%s", o)
		var final finalUploadError
		require.Falsef(t, errors.As(d.err, &final), "%s", o)
	}

	landed := &uploadTracker{id: testClusterID, want: "bundle-A", threshold: 2, posted: start, uncertain: errors.New("POST returned 409 Conflict")}
	runSteps(t, landed.decide, start, []step{
		{0, ok200(management.CABundleStateUPLOADED, "bundle-A"), keepPolling, ""},
		{5 * time.Second, ok200(management.CABundleStateUPLOADED, "bundle-A"), succeeded, ""},
	})
}

// TestUploadTrackerConfirmedUploadKeepsWaiting checks that a confirmed POST
// is not given up after uploadSettle: a slow upload must not be recorded as
// PENDING and replaced on the next apply. The upload timeout bounds it.
func TestUploadTrackerConfirmedUploadKeepsWaiting(t *testing.T) {
	start := time.Now()
	u := &uploadTracker{id: testClusterID, want: "bundle-A", threshold: 2, posted: start}

	runSteps(t, u.decide, start, []step{
		{uploadSettle, noBundle, keepPolling, ""},
		{3 * uploadSettle, noBundle, keepPolling, ""},
		{3*uploadSettle + 5*time.Second, ok200(management.CABundleStateUPLOADED, "bundle-A"), keepPolling, ""},
		{3*uploadSettle + 10*time.Second, ok200(management.CABundleStateUPLOADED, "bundle-A"), succeeded, ""},
	})
}
