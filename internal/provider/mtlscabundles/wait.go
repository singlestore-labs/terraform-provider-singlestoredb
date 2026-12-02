package mtlscabundles

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
)

// Variables so tests can shorten them.
var (
	pollInterval = 5 * time.Second
	// uploadSettle bounds how long an upload can still land after POST returns.
	// Probed uploads took 15-40 seconds, and removals about 25 seconds. The API
	// reports no in-progress state: GET returns 404 until the upload lands, a
	// second POST during that time is accepted, and a DELETE during that time
	// is a silent no-op. A confirmed POST is not bound by it (see noBundle).
	uploadSettle = 2 * time.Minute
	// clusterNotFoundGrace matches the cluster resource: a cluster that returns
	// 404 for this long is treated as deleted.
	clusterNotFoundGrace = time.Minute
	// clusterLookupInterval spaces out the cluster lookups behind 404s. A 404
	// is the normal reading while an upload is in progress and after a
	// removal, so looking the cluster up on every poll would double the calls.
	clusterLookupInterval = 30 * time.Second
)

// observation is one poll of GET /v2/clusters/{clusterID}/caBundle.
type observation struct {
	// status is the HTTP status code, or 0 when the request failed.
	status int
	// bundle is set on 200 with a JSON body.
	bundle *management.CABundle
	// clusterGone is set on 404 when the cluster itself is terminated or has
	// returned 404 for clusterNotFoundGrace. GET caBundle returns 404 both for
	// "no CA bundle" and for a missing or terminated cluster.
	clusterGone bool
	// err is the transport error when status is 0.
	err error
}

func (o observation) String() string {
	switch {
	case o.status == 0:
		return fmt.Sprintf("request failed: %v", o.err)
	case o.status == http.StatusNotFound && o.clusterGone:
		return "HTTP 404, cluster deleted or terminated"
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

// inPlace reports whether a bundle is in place: UPLOADED, or ERROR after a
// failed removal. ERROR after a failed upload has an empty caBundle.
func inPlace(b *management.CABundle) bool {
	return b != nil && b.CaBundle != "" && b.State != management.CABundleStatePENDING
}

// observer polls the CA bundle and, on 404, the cluster.
type observer struct {
	client management.ClientWithResponsesInterface
	id     management.ClusterID
	now    func() time.Time
	// clusterMissingSince is when the cluster started returning 404.
	clusterMissingSince time.Time
	// lastLookup is when the cluster was last looked up, and lastGone its result.
	lastLookup time.Time
	lastGone   bool
}

func newObserver(c management.ClientWithResponsesInterface, id management.ClusterID) *observer {
	return &observer{client: c, id: id, now: time.Now}
}

func (o *observer) observe(ctx context.Context) observation {
	resp, err := o.client.GetV2ClustersClusterIDCaBundleWithResponse(ctx, o.id)
	if err != nil {
		return observation{err: err}
	}

	obs := observation{status: resp.StatusCode(), bundle: resp.JSON200}
	if obs.status != http.StatusNotFound {
		if obs.status == http.StatusOK {
			// The cluster exists: forget earlier 404s so the grace starts
			// over, and look it up again on the next 404.
			o.clusterMissingSince, o.lastLookup, o.lastGone = time.Time{}, time.Time{}, false
		}

		return obs
	}

	if now := o.now(); o.lastLookup.IsZero() || now.Sub(o.lastLookup) >= clusterLookupInterval {
		o.lastLookup = now

		gone, lookupStatus := o.clusterGone(ctx)
		switch lookupStatus {
		case http.StatusUnauthorized, http.StatusForbidden:
			// Report the lookup's authorization failure so the wait stops.
			return observation{status: lookupStatus}
		case http.StatusOK, http.StatusNotFound:
			o.lastGone = gone
		default:
			// A failed or transient lookup tells nothing; keep the last result.
		}
	}
	obs.clusterGone = o.lastGone

	return obs
}

// clusterGone reports whether the cluster is terminated or has been missing
// for clusterNotFoundGrace, and the lookup's status code (0 when the request
// failed). The result is meaningful only for 200 and 404.
func (o *observer) clusterGone(ctx context.Context) (bool, int) {
	resp, err := o.client.GetV2ClustersClusterIDWithResponse(ctx, o.id, &management.GetV2ClustersClusterIDParams{})
	if err != nil {
		return false, 0
	}

	code := resp.StatusCode()
	switch {
	case code == http.StatusNotFound:
		now := o.now()
		if o.clusterMissingSince.IsZero() {
			o.clusterMissingSince = now
		}

		return now.Sub(o.clusterMissingSince) >= clusterNotFoundGrace, code
	case code != http.StatusOK:
		// 5xx or 429 neither confirms nor refutes the deletion, so the
		// not-found grace keeps running.
		return false, code
	case resp.JSON200 == nil:
		// An unreadable 200 (for example a proxy page) is reported like a
		// failed request, so the caller keeps its last result.
		return false, 0
	}

	o.clusterMissingSince = time.Time{}

	return util.Deref(resp.JSON200.State) == management.ClusterStateTERMINATED || resp.JSON200.TerminatedAt != nil, code
}

type outcome int

const (
	keepPolling outcome = iota
	succeeded
	failed
	// resendDelete means a bundle appeared after the removal looked complete:
	// an upload that was in flight landed after the DELETE, which the API
	// silently ignored.
	resendDelete
)

type decision struct {
	outcome outcome
	err     error
}

// finalUploadError marks an upload that did not land and will not: it failed,
// another upload replaced it, or the cluster is gone. Create does not record
// the resource, because nothing it uploaded is in place.
type finalUploadError struct{ err error }

func (e finalUploadError) Error() string { return e.err.Error() }
func (e finalUploadError) Unwrap() error { return e.err }

func finalUpload(err error) decision {
	return decision{outcome: failed, err: finalUploadError{err: err}}
}

var errAuth = errors.New("authentication or authorization failure")

func authDecision(status int) (decision, bool) {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return decision{outcome: failed, err: fmt.Errorf("status code %s; %w", http.StatusText(status), errAuth)}, true
	}

	return decision{}, false
}

// bundleMatches compares exactly first because the API echoes the bundle
// byte for byte; the certificate comparison guards against normalization.
func bundleMatches(got, want string) bool {
	return got == want || sameCertificates(got, want)
}

// uploadTracker decides when an upload is complete. The API reports no
// in-progress state, so success means the uploaded bundle is returned for
// threshold consecutive polls.
type uploadTracker struct {
	id        management.ClusterID
	want      string
	threshold int
	// hadError is set when GET reported ERROR before the upload. ERROR sticks
	// until an upload completes, so after POST it may describe the earlier
	// attempt rather than this one.
	hadError bool
	// posted is when POST returned.
	posted time.Time
	// uncertain is set when POST did not confirm the upload, for example a
	// network error after the HTTP client's retries. The upload may never
	// have reached the API, so a missing bundle is tolerated only until
	// uploadSettle.
	uncertain error
	matches   int
}

func (u *uploadTracker) decide(o observation, now time.Time) decision {
	if d, ok := authDecision(o.status); ok {
		return d
	}

	if o.status != http.StatusOK || o.bundle == nil {
		u.matches = 0

		return u.noBundle(o, now)
	}

	if o.bundle.State == management.CABundleStateUPLOADED && bundleMatches(o.bundle.CaBundle, u.want) {
		u.matches++
		if u.matches >= u.threshold {
			return decision{outcome: succeeded}
		}

		return decision{outcome: keepPolling}
	}

	u.matches = 0
	settled := now.Sub(u.posted) >= uploadSettle

	switch o.bundle.State {
	case management.CABundleStateUPLOADED:
		return u.otherBundle(settled)
	case management.CABundleStateERROR:
		return u.uploadError(util.Deref(o.bundle.ErrorMessage), settled)
	case management.CABundleStatePENDING:
	}

	return decision{outcome: keepPolling}
}

// noBundle handles a poll without a CA bundle.
func (u *uploadTracker) noBundle(o observation, now time.Time) decision {
	if o.status == http.StatusNotFound && o.clusterGone {
		return finalUpload(fmt.Errorf("cluster %s was deleted or terminated", u.id))
	}

	// An unconfirmed POST gives up once its upload would have landed: it may
	// never have reached the API. Not final: it may still land, so Create
	// records the resource as PENDING. A confirmed POST waits for the full
	// upload timeout, because giving up on a slow upload would replace it on
	// the next apply and interrupt mTLS logins.
	if o.status == http.StatusNotFound && u.uncertain != nil && now.Sub(u.posted) >= uploadSettle {
		return decision{outcome: failed, err: fmt.Errorf("the upload request for cluster %s did not complete (%w), and no CA bundle appeared within %s; last observed: %s",
			u.id, u.uncertain, uploadSettle, o)}
	}

	// 404 while the upload is in progress; 5xx, 429, and transport errors
	// are transient.
	return decision{outcome: keepPolling}
}

// otherBundle handles a different bundle in place. Another upload accepted
// just before this one can land first, so it fails only once this upload
// would have landed.
func (u *uploadTracker) otherBundle(settled bool) decision {
	if !settled {
		return decision{outcome: keepPolling}
	}

	return finalUpload(fmt.Errorf(
		"a different CA bundle is in place for the workspace group of cluster %s: another upload replaced this one. "+
			"Find the configuration or user that uploaded it; to manage it with Terraform, import it with terraform import ADDRESS %s",
		u.id, u.id))
}

func (u *uploadTracker) uploadError(msg string, settled bool) decision {
	if !u.hadError {
		return finalUpload(fmt.Errorf("uploading the CA bundle for cluster %s failed: %s. "+
			"Fix the bundle and run terraform apply again", u.id, msg))
	}

	if settled {
		return decision{outcome: failed, err: fmt.Errorf("the CA bundle of cluster %s still reports ERROR %s after the upload: %s. "+
			"The error may be from an upload before this one. Run terraform apply again to retry", u.id, uploadSettle, msg)}
	}

	return decision{outcome: keepPolling}
}

// removalTracker decides when a removal is complete: no bundle for threshold
// consecutive polls. When an upload may still be in flight, the absence must
// also last uploadSettle, and a bundle that appears gets another DELETE.
type removalTracker struct {
	id        management.ClusterID
	threshold int
	// settle is how long the bundle must stay absent; 0 unless an upload may
	// be in flight.
	settle time.Duration
	// hadError is set when GET reported ERROR with a bundle in place before
	// the DELETE, so a later ERROR may describe the earlier removal.
	hadError bool
	// deleted is when DELETE returned.
	deleted   time.Time
	goneCount int
	goneSince time.Time
}

func (r *removalTracker) decide(o observation, now time.Time) decision {
	if d, ok := authDecision(o.status); ok {
		return d
	}

	switch {
	case o.status == http.StatusNotFound && o.clusterGone:
		return decision{outcome: succeeded}
	case o.status == http.StatusNotFound:
		return r.gone(now)
	case o.status != http.StatusOK || o.bundle == nil:
		// 5xx, 429, and transport errors are transient. They neither confirm
		// nor contradict the removal.
		return decision{outcome: keepPolling}
	case o.bundle.State != management.CABundleStateERROR:
		return r.present(now)
	case inPlace(o.bundle):
		return r.removalError(o, now)
	default:
		// A failed upload leaves ERROR with no bundle in place, and the API
		// keeps reporting it until a new upload completes.
		return r.gone(now)
	}
}

// present handles a bundle that is still, or again, in place.
func (r *removalTracker) present(now time.Time) decision {
	// A bundle after an absence is an upload that landed after the DELETE. A
	// bundle still in place long after the DELETE means it was lost, for
	// example because the resent DELETE failed. Removals took about 25 seconds.
	if r.goneCount > 0 || now.Sub(r.deleted) >= uploadSettle {
		if r.goneCount > 0 {
			// The in-flight upload has landed; once this DELETE removes it,
			// nothing else can land, so its absence needs no settle window.
			r.settle = 0
		}
		r.goneCount = 0
		r.deleted = now

		return decision{outcome: resendDelete}
	}

	// The removal is still in progress: the old bundle is returned until it completes.
	return decision{outcome: keepPolling}
}

func (r *removalTracker) gone(now time.Time) decision {
	if r.goneCount == 0 {
		r.goneSince = now
	}
	r.goneCount++

	if r.goneCount >= r.threshold && now.Sub(r.goneSince) >= r.settle {
		return decision{outcome: succeeded}
	}

	return decision{outcome: keepPolling}
}

func (r *removalTracker) removalError(o observation, now time.Time) decision {
	r.goneCount = 0
	msg := util.Deref(o.bundle.ErrorMessage)
	if !r.hadError {
		return decision{outcome: failed, err: fmt.Errorf("removing the CA bundle of cluster %s failed: %s. "+
			"The bundle is still in place; run terraform destroy or terraform apply again to retry", r.id, msg)}
	}

	if now.Sub(r.deleted) >= uploadSettle {
		return decision{outcome: failed, err: fmt.Errorf("the CA bundle of cluster %s still reports ERROR %s after the removal: %s. "+
			"The error may be from a removal before this one. Run terraform destroy or terraform apply again to retry", r.id, uploadSettle, msg)}
	}

	return decision{outcome: keepPolling}
}

// poll observes until decide succeeds or fails, or timeout elapses. resend is
// called on resendDelete. It returns the last completed observation. now is
// passed to decide; the timeout uses the real clock.
func poll(
	ctx context.Context,
	timeout time.Duration,
	observe func(context.Context) observation,
	decide func(observation, time.Time) decision,
	resend func(context.Context) (int, error),
	now func() time.Time,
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

		d := decide(last, now())
		switch d.outcome {
		case succeeded:
			return last, nil
		case failed:
			return last, d.err
		case resendDelete:
			var rerr error
			if last, rerr = resendObserved(waitCtx, resend, last); rerr != nil {
				return last, rerr
			}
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

// resendObserved sends DELETE again. resend returns the HTTP status code, or 0
// when the request failed. 401 and 403 stop the wait. Other failures are
// recorded as the last observation so a timeout reports them; the removal
// wait sends DELETE again if the bundle stays in place.
func resendObserved(ctx context.Context, resend func(context.Context) (int, error), last observation) (observation, error) {
	code, err := resend(ctx)
	if d, ok := authDecision(code); ok {
		return observation{status: code}, fmt.Errorf("resending DELETE: %w", d.err)
	}

	if err != nil && ctx.Err() == nil {
		return observation{err: fmt.Errorf("resending DELETE: %w", err)}, nil
	}

	return last, nil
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
