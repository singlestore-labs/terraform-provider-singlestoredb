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
	// is a silent no-op. An unconfirmed POST gives up after it, and the
	// removal of an unconfirmed (PENDING) upload waits it out. A confirmed
	// POST is not bound by it (see uploadTracker.decide).
	uploadSettle = 2 * time.Minute
	// absenceTimeout bounds how long Read spends confirming that a bundle is gone.
	absenceTimeout = time.Minute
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
	// sendDelete asks poll to send DELETE: the expected bundle is in place,
	// and no DELETE is outstanding for it.
	sendDelete
)

type decision struct {
	outcome outcome
	err     error
}

// finalUploadError marks an upload that did not land and will not: it failed,
// or the cluster is gone. Create does not record the resource, because
// nothing it uploaded is in place.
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

// absent reports a readable observation with nothing in place: 404, or an
// empty bundle, which a failed upload leaves behind with ERROR.
func absent(o observation) bool {
	return o.status == http.StatusNotFound || (o.bundle != nil && o.bundle.CaBundle == "")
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
	// network error after the HTTP client's retries.
	uncertain error
	matches   int
}

func (u *uploadTracker) decide(o observation, now time.Time) decision {
	if d, ok := authDecision(o.status); ok {
		return d
	}

	if d, ok := u.final(o); ok {
		return d
	}

	if b := o.bundle; b != nil && b.State == management.CABundleStateUPLOADED && bundleMatches(b.CaBundle, u.want) {
		u.matches++
		if u.matches >= u.threshold {
			return decision{outcome: succeeded}
		}

		return decision{outcome: keepPolling}
	}
	u.matches = 0

	// Anything else can still turn into this upload: 404 until it lands,
	// another upload accepted just before it, ERROR from an earlier attempt,
	// or a transient failure. A confirmed POST waits for the full upload
	// timeout, because giving up on a slow upload would replace it on the
	// next apply. An unconfirmed POST may never have reached the API, so it
	// gives up once it would have landed. Neither is final: the upload may
	// still land, so Create records the resource as PENDING.
	if u.uncertain != nil && now.Sub(u.posted) >= uploadSettle {
		return decision{outcome: failed, err: fmt.Errorf("the upload request for cluster %s did not complete (%w), "+
			"and the uploaded CA bundle did not appear within %s; last observed: %s", u.id, u.uncertain, uploadSettle, o)}
	}

	return decision{outcome: keepPolling}
}

// final reports an upload that will not land: the cluster is gone, or the
// upload reported ERROR, which an earlier attempt cannot explain.
func (u *uploadTracker) final(o observation) (decision, bool) {
	if o.status == http.StatusNotFound && o.clusterGone {
		return finalUpload(fmt.Errorf("cluster %s was deleted or terminated", u.id)), true
	}

	if b := o.bundle; b != nil && b.State == management.CABundleStateERROR && !u.hadError {
		return finalUpload(fmt.Errorf("uploading the CA bundle for cluster %s failed: %s. "+
			"Fix the bundle and run terraform apply again", u.id, util.Deref(b.ErrorMessage))), true
	}

	return decision{}, false
}

// removalTracker decides when a removal is complete: nothing in place for
// threshold consecutive readable polls, and not before settleUntil. DELETE
// removes whatever bundle the group has, so the tracker asks for one only
// while the expected bundle is in place, and stops if another one is.
type removalTracker struct {
	id        management.ClusterID
	want      string
	threshold int
	// settleUntil is when every upload accepted before the removal started
	// has landed. It is zero unless the upload is unconfirmed (PENDING), and
	// it does not move, so it covers any number of late uploads.
	settleUntil time.Time
	// deleteSent is set from a DELETE until the bundle is next absent. The
	// API returns the bundle until the removal completes, and ignores a
	// DELETE while an upload is in progress; that upload then appears after
	// an absence and gets a new DELETE.
	deleteSent bool
	// sentAt is when the last DELETE was sent, and errorBefore whether the
	// bundle reported ERROR then, so a later ERROR may describe an earlier
	// failed removal.
	sentAt      time.Time
	errorBefore bool
	absentCount int
}

func (r *removalTracker) decide(o observation, now time.Time) decision {
	if d, ok := authDecision(o.status); ok {
		return d
	}

	if o.status == http.StatusNotFound && o.clusterGone {
		return decision{outcome: succeeded}
	}

	if absent(o) {
		return r.gone(now)
	}

	// Only consecutive readable absences count: anything else starts over.
	r.absentCount = 0
	b := o.bundle

	switch {
	case !inPlace(b):
		// 5xx, 429, transport errors, and unreadable responses neither
		// confirm nor contradict the removal.
		return decision{outcome: keepPolling}
	case !bundleMatches(b.CaBundle, r.want):
		return decision{outcome: failed, err: conflictError(r.id)}
	case !r.deleteSent:
		r.deleteSent, r.sentAt, r.errorBefore = true, now, b.State == management.CABundleStateERROR

		return decision{outcome: sendDelete}
	case b.State == management.CABundleStateERROR:
		return r.removalError(util.Deref(b.ErrorMessage), now)
	}

	// The removal is in progress: the bundle is returned until it completes.
	return decision{outcome: keepPolling}
}

func (r *removalTracker) gone(now time.Time) decision {
	r.deleteSent = false
	r.absentCount++
	if r.absentCount >= r.threshold && !now.Before(r.settleUntil) {
		return decision{outcome: succeeded}
	}

	return decision{outcome: keepPolling}
}

// deleteFailed lets the next reading of the bundle send DELETE again.
func (r *removalTracker) deleteFailed() {
	r.deleteSent = false
}

func (r *removalTracker) removalError(msg string, now time.Time) decision {
	if !r.errorBefore {
		return decision{outcome: failed, err: fmt.Errorf("removing the CA bundle of cluster %s failed: %s. "+
			"The bundle is still in place; run terraform destroy or terraform apply again to retry", r.id, msg)}
	}

	if now.Sub(r.sentAt) >= uploadSettle {
		return decision{outcome: failed, err: fmt.Errorf("the CA bundle of cluster %s still reports ERROR %s after the removal: %s. "+
			"The error may be from a removal before this one. Run terraform destroy or terraform apply again to retry", r.id, uploadSettle, msg)}
	}

	return decision{outcome: keepPolling}
}

// absenceTracker confirms an absence Read saw: it succeeds once nothing has
// been in place for threshold consecutive readable polls, or as soon as a
// bundle is in place again. The caller tells them apart by the observation.
type absenceTracker struct {
	threshold   int
	absentCount int
}

func (a *absenceTracker) decide(o observation, _ time.Time) decision {
	if d, ok := authDecision(o.status); ok {
		return d
	}

	switch {
	case o.status == http.StatusNotFound && o.clusterGone, inPlace(o.bundle):
		return decision{outcome: succeeded}
	case absent(o):
		a.absentCount++
		if a.absentCount >= a.threshold {
			return decision{outcome: succeeded}
		}
	default:
		a.absentCount = 0
	}

	return decision{outcome: keepPolling}
}

func conflictError(id management.ClusterID) error {
	return fmt.Errorf("a different CA bundle is in place for the workspace group of cluster %s, so Terraform did not remove it: "+
		"DELETE removes whatever bundle the group has. %s", id, conflictRemedy(id))
}

func conflictRemedy(id management.ClusterID) string {
	return fmt.Sprintf("If another configuration manages that bundle, remove this resource from state with terraform state rm ADDRESS; "+
		"to manage it here instead, then import it with terraform import ADDRESS %s", id)
}

// poll observes until decide succeeds or fails, or timeout elapses. send is
// called on sendDelete. It returns the last completed observation. now is
// passed to decide; the timeout uses the real clock.
func poll(
	ctx context.Context,
	timeout time.Duration,
	observe func(context.Context) observation,
	decide func(observation, time.Time) decision,
	send func(context.Context) (int, error),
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
		case sendDelete:
			var serr error
			if last, serr = sendObserved(waitCtx, send, last); serr != nil {
				return last, serr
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

// sendObserved sends DELETE. send returns the HTTP status code, or 0 when the
// request failed. 401 and 403 stop the wait. Other failures are recorded as
// the last observation so a timeout reports them; the removal wait sends
// DELETE again on its next reading of the bundle.
func sendObserved(ctx context.Context, send func(context.Context) (int, error), last observation) (observation, error) {
	code, err := send(ctx)
	if d, ok := authDecision(code); ok {
		return observation{status: code}, fmt.Errorf("sending DELETE: %w", d.err)
	}

	if err != nil && ctx.Err() == nil {
		return observation{err: fmt.Errorf("sending DELETE: %w", err)}, nil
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
