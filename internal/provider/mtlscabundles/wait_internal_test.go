package mtlscabundles

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
	"github.com/stretchr/testify/require"
)

func ok200(state management.CABundleState, bundle string, msg ...string) observation {
	b := &management.CABundle{State: state, CaBundle: bundle}
	if len(msg) > 0 {
		b.ErrorMessage = util.Ptr(msg[0])
	}

	return observation{status: http.StatusOK, bundle: b}
}

var (
	noBundle     = observation{status: http.StatusNotFound}
	transient    = observation{err: errors.New("connection reset")}
	serverError  = observation{status: http.StatusInternalServerError}
	noJSON       = observation{status: http.StatusOK}
	unauthorized = observation{status: http.StatusUnauthorized}
	forbidden    = observation{status: http.StatusForbidden}
)

func TestUploaded(t *testing.T) {
	ca, _ := newTestCAPEM(t, "ca")
	other, _ := newTestCAPEM(t, "other")
	decide := uploaded(ca)

	tests := []struct {
		name string
		obs  observation
		want outcome
	}{
		{"uploaded", ok200(management.CABundleStateUPLOADED, ca), succeeded},
		{"uploaded with other line endings", ok200(management.CABundleStateUPLOADED, strings.ReplaceAll(ca, "\n", "\r\n")), succeeded},
		{"404 while the upload is in progress", noBundle, keepPolling},
		{"ERROR, possibly from an earlier attempt", ok200(management.CABundleStateERROR, "", "bad"), keepPolling},
		{"a different bundle", ok200(management.CABundleStateUPLOADED, other), keepPolling},
		{"same bundle, PENDING", ok200(management.CABundleStatePENDING, ca), keepPolling},
		{"same bundle in place after a failed removal", ok200(management.CABundleStateERROR, ca, "removal failed"), succeeded},
		{"transport error", transient, keepPolling},
		{"5xx", serverError, keepPolling},
		{"200 without JSON", noJSON, keepPolling},
		{"401", unauthorized, failed},
		{"403", forbidden, failed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decide(tt.obs)
			require.Equal(t, tt.want, got)
			if tt.want == failed {
				require.ErrorIs(t, err, errAuth)
			}
		})
	}
}

func TestRemoved(t *testing.T) {
	tests := []struct {
		name string
		obs  observation
		want outcome
	}{
		{"404", noBundle, succeeded},
		{"empty bundle after a failed upload", ok200(management.CABundleStateERROR, "", "upload failed"), succeeded},
		{"still in place", ok200(management.CABundleStateUPLOADED, "bundle-A"), keepPolling},
		{"removal failed, still in place", ok200(management.CABundleStateERROR, "bundle-A", "removal failed"), keepPolling},
		{"transport error", transient, keepPolling},
		{"5xx", serverError, keepPolling},
		{"200 without JSON", noJSON, keepPolling},
		{"401", unauthorized, failed},
		{"403", forbidden, failed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := removed(tt.obs)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestSettled(t *testing.T) {
	tests := []struct {
		name string
		obs  observation
		want outcome
	}{
		{"404, the upload may be in flight", noBundle, keepPolling},
		{"empty bundle after a failed attempt", ok200(management.CABundleStateERROR, "", "upload failed"), keepPolling},
		{"a bundle landed", ok200(management.CABundleStateUPLOADED, "bundle-A"), succeeded},
		{"a bundle in place after a failed removal", ok200(management.CABundleStateERROR, "bundle-A", "removal failed"), succeeded},
		{"transport error", transient, keepPolling},
		{"5xx", serverError, keepPolling},
		{"200 without JSON", noJSON, keepPolling},
		{"401", unauthorized, failed},
		{"403", forbidden, failed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := settled(tt.obs)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestPoll(t *testing.T) {
	prev := pollInterval
	pollInterval = time.Millisecond
	t.Cleanup(func() { pollInterval = prev })

	keep := func(observation) (outcome, error) { return keepPolling, nil }

	t.Run("succeeds", func(t *testing.T) {
		n := 0
		err := poll(t.Context(), time.Second,
			func(context.Context) observation {
				n++
				if n < 3 {
					return noBundle
				}

				return ok200(management.CABundleStateUPLOADED, "bundle-A")
			},
			uploaded("bundle-A"))
		require.NoError(t, err)
		require.Equal(t, 3, n)
	})

	t.Run("fails with the decision error", func(t *testing.T) {
		err := poll(t.Context(), time.Second,
			func(context.Context) observation { return unauthorized },
			removed)
		require.ErrorIs(t, err, errAuth)
	})

	t.Run("times out with the last observation", func(t *testing.T) {
		err := poll(t.Context(), 20*time.Millisecond,
			func(context.Context) observation { return ok200(management.CABundleStateERROR, "", "bad cert") },
			keep)
		require.ErrorContains(t, err, "timed out after 20ms; last observed: HTTP 200, state ERROR, 0-byte bundle, error: bad cert")
	})

	t.Run("a request cut off by the deadline does not replace the last observation", func(t *testing.T) {
		n := 0
		err := poll(t.Context(), 50*time.Millisecond,
			func(ctx context.Context) observation {
				n++
				if n == 1 {
					return noBundle
				}
				<-ctx.Done()

				return observation{err: ctx.Err()}
			},
			keep)
		require.ErrorContains(t, err, "last observed: HTTP 404, no CA bundle")
	})

	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		err := poll(ctx, time.Minute,
			func(context.Context) observation {
				cancel()

				return noBundle
			},
			keep)
		require.ErrorContains(t, err, "canceled")
	})
}

func TestObservationString(t *testing.T) {
	require.Equal(t, "HTTP 404, no CA bundle", noBundle.String())
	require.Equal(t, "request failed: connection reset", transient.String())
	require.Equal(t, "HTTP 200 without a JSON CA bundle", noJSON.String())
	require.Equal(t, "HTTP 500 Internal Server Error", serverError.String())
	require.Equal(t, "HTTP 200, state ERROR, 0-byte bundle, error: bad", ok200(management.CABundleStateERROR, "", "bad").String())
}
