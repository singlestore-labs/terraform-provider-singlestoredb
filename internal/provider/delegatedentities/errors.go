package delegatedentities

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
)

// parseImportID splits an import ID of the form "<cluster_id>/<entity>" on the
// first slash only, because AWS IAM role ARNs contain slashes in the role path.
// It returns both the parsed UUID and the raw cluster ID string so callers can
// preserve the user's original formatting in state.
func parseImportID(raw string) (management.ClusterID, string, string, *util.SummaryWithDetailError) {
	clusterIDStr, entity, ok := strings.Cut(raw, "/")
	if !ok || clusterIDStr == "" || entity == "" {
		return management.ClusterID{}, "", "", &util.SummaryWithDetailError{
			Summary: "Invalid import ID",
			Detail:  fmt.Sprintf("Expected import ID in the format '<cluster_id>/<entity>', got %q.", raw),
		}
	}

	clusterID, err := util.ParseClusterID(clusterIDStr)
	if err != nil {
		return management.ClusterID{}, "", "", &util.SummaryWithDetailError{
			Summary: "Invalid import ID",
			Detail:  fmt.Sprintf("The cluster ID prefix in %q is not a valid UUID: %s", raw, err.Detail),
		}
	}

	return clusterID, clusterIDStr, entity, nil
}

func formatResourceID(clusterID, entity string) string {
	return fmt.Sprintf("%s/%s", clusterID, entity)
}

func hasDelegatedEntitiesList(result *management.DelegatedEntitiesResult) bool {
	return result != nil && result.Entities != nil
}

func findDelegatedEntity(entities []management.DelegatedEntity, entity string) (management.DelegatedEntity, bool) {
	for _, item := range entities {
		if item.Entity == entity {
			return item, true
		}
	}

	return management.DelegatedEntity{}, false
}

// delegatedEntityStatusOption returns a util.StatusOKOption that maps
// workload-identity-specific 409 and 403 responses to clearer diagnostics,
// while letting util.StatusOK handle authorization/billing 403s and all other
// status codes.
func delegatedEntityStatusOption(resp util.StatusCoder) util.StatusOKOption {
	return func(code int) (bool, *util.SummaryWithDetailError) {
		switch code {
		case http.StatusConflict:
			return true, &util.SummaryWithDetailError{
				Summary: fmt.Sprintf("SingleStore API client returned status code %s", http.StatusText(code)),
				Detail: "Cloud workload identity is not configured for this cluster's workspace group.\n\n" +
					"SingleStore client response body: " + util.MaybeBody(resp),
			}
		case http.StatusForbidden:
			body := util.MaybeBody(resp)
			if util.IsAuthOrBillingForbidden(body) {
				return false, nil
			}

			return true, &util.SummaryWithDetailError{
				Summary: fmt.Sprintf("SingleStore API client returned status code %s", http.StatusText(code)),
				Detail: "Cloud workload identity and delegated entities are not supported for this cluster type or organization (AWS dedicated clusters only, not available on Shared Edition).\n\n" +
					"SingleStore client response body: " + body,
			}
		default:
			return false, nil
		}
	}
}

func unreadableDelegatedEntitiesError(clusterID management.ClusterID, resp *management.GetV2ClustersClusterIDDelegatedEntitiesResponse) *util.SummaryWithDetailError {
	return &util.SummaryWithDetailError{
		Summary: "Delegated entity read returned an unreadable response",
		Detail: fmt.Sprintf("GET /v2/clusters/%s/delegatedEntities returned status code OK without a JSON list (Content-Type %q). Try again later.",
			clusterID, responseContentType(resp.HTTPResponse)),
	}
}
