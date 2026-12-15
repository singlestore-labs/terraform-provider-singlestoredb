package delegatedentities

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
)

const (
	pollGrace                           = 30 * time.Second
	delegatedEntityPostReconcileTimeout = 15 * time.Second
)

// delegatedEntityNotFoundGrace is how long Read and post-create waits tolerate
// consecutive 404 responses before concluding the cluster is gone. It is a
// variable so tests can shorten it.
var delegatedEntityNotFoundGrace = time.Minute

type notFoundTracker struct {
	grace time.Duration
	now   func() time.Time
	since time.Time
}

func newNotFoundTracker() *notFoundTracker {
	return &notFoundTracker{grace: delegatedEntityNotFoundGrace, now: time.Now}
}

func (t *notFoundTracker) notFound() bool {
	now := t.now()
	if t.since.IsZero() {
		t.since = now
	}

	return now.Sub(t.since) >= t.grace
}

func (t *notFoundTracker) found() {
	t.since = time.Time{}
}

func delegatedEntityPollError(ctx, pollCtx context.Context, clusterID management.ClusterID, err error, lastCondition error) *retry.RetryError {
	if ctx.Err() != nil {
		return retry.NonRetryableError(fmt.Errorf("failed to get delegated entities for cluster %s: %w", clusterID, err))
	}
	if pollCtx.Err() != nil {
		if lastCondition != nil {
			return retry.NonRetryableError(lastCondition)
		}

		return retry.NonRetryableError(fmt.Errorf("failed to get delegated entities for cluster %s: %w", clusterID, err))
	}

	return retry.RetryableError(fmt.Errorf("failed to get delegated entities for cluster %s: %w", clusterID, err))
}

// delegatedEntityResponseError classifies a Management API response during a
// post-create poll. 401, 403, and 409 stop immediately; 404 gets a time-based
// grace period; 5xx, 429, and non-JSON 200 responses retry.
func delegatedEntityResponseError(clusterID management.ClusterID, resp *management.GetV2ClustersClusterIDDelegatedEntitiesResponse, notFound *notFoundTracker) *retry.RetryError {
	code := resp.StatusCode()
	if code == http.StatusNotFound {
		err := fmt.Errorf("cluster %s not found (status %s)", clusterID, http.StatusText(code))
		if notFound.notFound() {
			return retry.NonRetryableError(err)
		}

		return retry.RetryableError(err)
	}

	notFound.found()

	switch {
	case isRetryableStatus(code):
		return retry.RetryableError(fmt.Errorf("failed to get delegated entities for cluster %s: status %s: %s", clusterID, http.StatusText(code), util.MaybeBody(resp)))
	case code != http.StatusOK:
		return retry.NonRetryableError(util.StatusOK(resp, nil, delegatedEntityStatusOption(resp)))
	case !hasDelegatedEntitiesList(resp.JSON200):
		return retry.RetryableError(fmt.Errorf("failed to get delegated entities for cluster %s: status code OK but the response is not JSON (Content-Type %q)", clusterID, responseContentType(resp.HTTPResponse)))
	default:
		return nil
	}
}

func isRetryableStatus(code int) bool {
	return code >= http.StatusInternalServerError || code == http.StatusTooManyRequests
}

func responseContentType(resp *http.Response) string {
	if resp == nil {
		return ""
	}

	return resp.Header.Get("Content-Type")
}

func waitErrorDetail(ctx context.Context, timeout time.Duration, stopped bool, err error, timedOut string) string {
	switch {
	case ctx.Err() != nil:
		return fmt.Sprintf("The wait was canceled (%s); last error: %s", ctx.Err(), err)
	case stopped:
		return err.Error()
	default:
		return fmt.Sprintf("%s within %s: %s", timedOut, timeout, err)
	}
}

// waitForDelegatedEntity polls GET /v2/clusters/{clusterID}/delegatedEntities
// until entity appears in the returned list or timeout elapses.
func waitForDelegatedEntity(ctx context.Context, c management.ClientWithResponsesInterface, clusterID management.ClusterID, entity string, timeout time.Duration) (management.DelegatedEntity, *util.SummaryWithDetailError) {
	var result management.DelegatedEntity
	notFound := newNotFoundTracker()
	var stopped atomic.Bool
	var lastCondition error

	pollCtx, cancel := context.WithTimeout(ctx, timeout+pollGrace)
	defer cancel()

	if err := retry.RetryContext(ctx, timeout, func() *retry.RetryError {
		resp, err := c.GetV2ClustersClusterIDDelegatedEntitiesWithResponse(pollCtx, clusterID)
		if err != nil {
			return delegatedEntityPollError(ctx, pollCtx, clusterID, err, lastCondition)
		}

		if rerr := delegatedEntityResponseError(clusterID, resp, notFound); rerr != nil {
			stopped.Store(!rerr.Retryable)
			if rerr.Retryable {
				lastCondition = rerr.Err
			}

			return rerr
		}

		found, ok := findDelegatedEntity(*resp.JSON200, entity)
		if !ok {
			condErr := fmt.Errorf("delegated entity %q not yet present for cluster %s (observed %d delegated entities)", entity, clusterID, len(*resp.JSON200))
			lastCondition = condErr

			return retry.RetryableError(condErr)
		}

		result = found

		return nil
	}); err != nil {
		return management.DelegatedEntity{}, &util.SummaryWithDetailError{
			Summary: fmt.Sprintf("Failed to confirm delegated entity %q for cluster %s", entity, clusterID),
			Detail:  waitErrorDetail(ctx, timeout, stopped.Load(), err, fmt.Sprintf("Delegated entity %q did not appear for cluster %s", entity, clusterID)),
		}
	}

	return result, nil
}

// readDelegatedEntities fetches the cluster's delegated entities. If the API
// returns 404, it retries for delegatedEntityNotFoundGrace before concluding
// the cluster is genuinely deleted, so a transient 404 does not drop state and
// orphan an existing registration. If another error occurs during the grace
// window, that error is returned so Terraform preserves state.
func readDelegatedEntities(ctx context.Context, c management.ClientWithResponsesInterface, clusterID management.ClusterID) (*management.GetV2ClustersClusterIDDelegatedEntitiesResponse, bool, *util.SummaryWithDetailError) {
	listResp, err := c.GetV2ClustersClusterIDDelegatedEntitiesWithResponse(ctx, clusterID)
	if serr := util.StatusOK(listResp, err, util.ReturnNilOnNotFound, delegatedEntityStatusOption(listResp)); serr != nil {
		return nil, false, serr
	}

	if listResp.StatusCode() != http.StatusNotFound {
		return listResp, false, nil
	}

	notFound := newNotFoundTracker()
	if notFound.notFound() {
		return nil, true, nil
	}

	var confirmedResp *management.GetV2ClustersClusterIDDelegatedEntitiesResponse
	confirmedNotFound := false

	pollCtx, cancel := context.WithTimeout(ctx, delegatedEntityNotFoundGrace+pollGrace)
	defer cancel()

	pollErr := retry.RetryContext(pollCtx, delegatedEntityNotFoundGrace+pollGrace, func() *retry.RetryError {
		resp, reqErr := c.GetV2ClustersClusterIDDelegatedEntitiesWithResponse(pollCtx, clusterID)
		if serr := util.StatusOK(resp, reqErr, util.ReturnNilOnNotFound, delegatedEntityStatusOption(resp)); serr != nil {
			return retry.NonRetryableError(serr)
		}

		if resp.StatusCode() == http.StatusNotFound {
			if notFound.notFound() {
				confirmedNotFound = true

				return nil
			}

			return retry.RetryableError(fmt.Errorf("cluster %s not found (status %s)", clusterID, http.StatusText(http.StatusNotFound)))
		}

		confirmedResp = resp

		return nil
	})
	// Handle pollErr first: on an interrupted poll the callback-owned
	// variables must not be read. pollErr already carries the API diagnostic
	// when the callback returned a non-retryable error.
	if pollErr != nil {
		var apiDiag *util.SummaryWithDetailError
		if errors.As(pollErr, &apiDiag) {
			return nil, false, apiDiag
		}

		return nil, false, &util.SummaryWithDetailError{
			Summary: fmt.Sprintf("Failed to read delegated entities for cluster %s", clusterID),
			Detail:  pollErr.Error(),
		}
	}
	if confirmedNotFound {
		return nil, true, nil
	}

	return confirmedResp, false, nil
}
