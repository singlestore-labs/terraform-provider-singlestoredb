package mtlscabundles

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/config"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
)

// Variables so tests can shorten them.
var (
	pollInterval   = 5 * time.Second
	uploadTimeout  = config.MTLSCABundleUploadTimeout
	removalTimeout = config.MTLSCABundleRemovalTimeout
)

// observation is one poll of GET /v2/clusters/{clusterID}/caBundle.
type observation struct {
	// status is the HTTP status code, or 0 when the request failed.
	status int
	// bundle is set on 200 with a JSON body.
	bundle *management.CABundle
	// err is the transport error when status is 0.
	err error
}

func (o observation) String() string {
	switch {
	case o.status == 0:
		return fmt.Sprintf("request failed: %v", o.err)
	case o.status == http.StatusNotFound:
		return "HTTP 404, no CA bundle"
	case o.status == http.StatusOK && o.bundle == nil:
		return "HTTP 200 without a JSON CA bundle"
	case o.status == http.StatusOK:
		s := fmt.Sprintf("HTTP 200, state %s, %d-byte bundle", o.bundle.State, len(o.bundle.CaBundle))
		if msg := util.Deref(o.bundle.ErrorMessage); msg != "" {
			s += ", error: " + msg
		}

		return s
	default:
		return fmt.Sprintf("HTTP %d %s", o.status, http.StatusText(o.status))
	}
}

// absent reports a readable response with nothing in place: 404, or an empty
// bundle, which a failed upload leaves behind with ERROR.
func (o observation) absent() bool {
	return o.status == http.StatusNotFound || (o.bundle != nil && o.bundle.CaBundle == "")
}

func observe(ctx context.Context, c management.ClientWithResponsesInterface, id management.ClusterID) observation {
	resp, err := c.GetV2ClustersClusterIDCaBundleWithResponse(ctx, id)
	if err != nil {
		return observation{err: err}
	}

	return observation{status: resp.StatusCode(), bundle: resp.JSON200}
}

type outcome int

const (
	keepPolling outcome = iota
	succeeded
	failed
)

var errAuth = errors.New("authentication or authorization failure")

// stopOnAuth fails on 401 and 403, which retrying will not fix.
func stopOnAuth(o observation) (outcome, error) {
	if o.status == http.StatusUnauthorized || o.status == http.StatusForbidden {
		return failed, fmt.Errorf("status code %s; %w", http.StatusText(o.status), errAuth)
	}

	return keepPolling, nil
}

// sameBundle compares exactly first because the API echoes the bundle byte
// for byte; the certificate comparison guards against normalization.
func sameBundle(a, b string) bool {
	return a == b || sameCertificates(a, b)
}

// uploaded is the upload wait: done once GET returns the uploaded bundle.
// Anything else keeps polling until the timeout, including 404 while the
// upload is in progress and ERROR, which can be left by an earlier attempt.
func uploaded(want string) func(observation) (outcome, error) {
	return func(o observation) (outcome, error) {
		if out, err := stopOnAuth(o); err != nil {
			return out, err
		}

		if o.bundle != nil && o.bundle.State == management.CABundleStateUPLOADED && sameBundle(o.bundle.CaBundle, want) {
			return succeeded, nil
		}

		return keepPolling, nil
	}
}

// removed is the removal wait: done once nothing is in place.
func removed(o observation) (outcome, error) {
	if out, err := stopOnAuth(o); err != nil {
		return out, err
	}

	if o.absent() {
		return succeeded, nil
	}

	return keepPolling, nil
}

// poll observes until decide succeeds or fails, or timeout elapses, and
// returns the last completed observation.
func poll(
	ctx context.Context,
	timeout time.Duration,
	observe func(context.Context) observation,
	decide func(observation) (outcome, error),
) (observation, error) {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	last := observation{err: errors.New("no response yet")}
	for {
		obs := observe(waitCtx)
		if waitCtx.Err() != nil {
			// A request cut short by the deadline says nothing about the bundle.
			break
		}
		last = obs

		out, err := decide(last)
		switch out {
		case succeeded:
			return last, nil
		case failed:
			return last, err
		case keepPolling:
		}

		if !sleep(waitCtx, pollInterval) {
			break
		}
	}

	if ctx.Err() != nil {
		return last, fmt.Errorf("the wait was canceled (%w); last observed: %s", ctx.Err(), last)
	}

	return last, fmt.Errorf("timed out after %s; last observed: %s", timeout, last)
}

// sleep waits for d and reports whether ctx is still live.
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}
