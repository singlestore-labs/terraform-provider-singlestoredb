package delegatedentities

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
)

func parseClusterID(raw string) (management.ClusterID, *util.SummaryWithDetailError) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return management.ClusterID{}, &util.SummaryWithDetailError{
			Summary: "Invalid cluster ID",
			Detail:  fmt.Sprintf("Cluster ID %q is not a valid UUID: %s", raw, err),
		}
	}

	return id, nil
}

func findDelegatedEntity(entities []management.DelegatedEntity, entity string) (management.DelegatedEntity, bool) {
	for _, item := range entities {
		if item.Entity == entity {
			return item, true
		}
	}

	return management.DelegatedEntity{}, false
}

// delegatedEntityAPIError wraps util.StatusOK with clearer guidance for
// workload-identity-specific status codes (409 and 403).
func delegatedEntityAPIError(resp util.StatusCoder, err error, opts ...util.StatusOKOption) *util.SummaryWithDetailError {
	if err != nil {
		return util.StatusOK(resp, err, opts...)
	}

	code := resp.StatusCode()
	for _, opt := range opts {
		if override, res := opt(code); override {
			return res
		}
	}

	body := util.MaybeBody(resp)
	switch code {
	case http.StatusConflict:
		return &util.SummaryWithDetailError{
			Summary: fmt.Sprintf("SingleStore API client returned status code %s", http.StatusText(code)),
			Detail: "Cloud workload identity is not configured for this cluster's workspace group.\n\n" +
				"SingleStore client response body: " + body,
		}
	case http.StatusForbidden:
		normalized := strings.ToLower(body)
		if isAuthOrBillingForbidden(normalized) {
			return util.StatusOK(resp, nil, opts...)
		}

		return &util.SummaryWithDetailError{
			Summary: fmt.Sprintf("SingleStore API client returned status code %s", http.StatusText(code)),
			Detail: "Cloud workload identity and delegated entities are not supported for this cluster type or organization (AWS dedicated clusters only, not available on Shared Edition).\n\n" +
				"SingleStore client response body: " + body,
		}
	default:
		return util.StatusOK(resp, nil, opts...)
	}
}

func isAuthOrBillingForbidden(normalizedBody string) bool {
	return strings.Contains(normalizedBody, "not authorized") ||
		strings.Contains(normalizedBody, "access denied") ||
		strings.Contains(normalizedBody, "permission denied") ||
		strings.Contains(normalizedBody, "credit") ||
		strings.Contains(normalizedBody, "no active plan") ||
		strings.Contains(normalizedBody, "billing")
}
