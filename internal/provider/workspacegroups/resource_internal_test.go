package workspacegroups

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/config"
	"github.com/stretchr/testify/require"
)

func TestToManagementUpdateWindow(t *testing.T) {
	t.Run("null object returns nil", func(t *testing.T) {
		result := toManagementUpdateWindow(t.Context(), types.ObjectNull(map[string]attr.Type{
			"hour": types.Int64Type,
			"day":  types.Int64Type,
		}))
		require.Nil(t, result)
	})

	t.Run("unknown object returns nil", func(t *testing.T) {
		result := toManagementUpdateWindow(t.Context(), types.ObjectUnknown(map[string]attr.Type{
			"hour": types.Int64Type,
			"day":  types.Int64Type,
		}))
		require.Nil(t, result)
	})

	t.Run("valid object converts correctly", func(t *testing.T) {
		obj, diags := types.ObjectValue(
			map[string]attr.Type{
				"hour": types.Int64Type,
				"day":  types.Int64Type,
			},
			map[string]attr.Value{
				"hour": types.Int64Value(12),
				"day":  types.Int64Value(3),
			},
		)
		require.False(t, diags.HasError())

		result := toManagementUpdateWindow(t.Context(), obj)
		require.NotNil(t, result)
		require.Equal(t, float32(12), result.Hour)
		require.Equal(t, float32(3), result.Day)
	})

	t.Run("boundary values", func(t *testing.T) {
		obj, diags := types.ObjectValue(
			map[string]attr.Type{
				"hour": types.Int64Type,
				"day":  types.Int64Type,
			},
			map[string]attr.Value{
				"hour": types.Int64Value(0),
				"day":  types.Int64Value(6),
			},
		)
		require.False(t, diags.HasError())

		result := toManagementUpdateWindow(t.Context(), obj)
		require.NotNil(t, result)
		require.Equal(t, float32(0), result.Hour)
		require.Equal(t, float32(6), result.Day)
	})
}

func TestToUpdateWindowResourceModel(t *testing.T) {
	t.Run("nil pointer returns null object", func(t *testing.T) {
		result := toUpdateWindowResourceModel(nil)
		require.True(t, result.IsNull())
	})

	t.Run("valid update window converts correctly", func(t *testing.T) {
		uw := &management.UpdateWindow{
			Hour: 15,
			Day:  2,
		}

		result := toUpdateWindowResourceModel(uw)
		require.False(t, result.IsNull())

		var model updateWindowResourceModel
		diags := result.As(t.Context(), &model, basetypes.ObjectAsOptions{})
		require.False(t, diags.HasError())

		require.Equal(t, int64(15), model.Hour.ValueInt64())
		require.Equal(t, int64(2), model.Day.ValueInt64())
	})

	t.Run("boundary values", func(t *testing.T) {
		uw := &management.UpdateWindow{
			Hour: 23,
			Day:  0,
		}

		result := toUpdateWindowResourceModel(uw)
		require.False(t, result.IsNull())

		var model updateWindowResourceModel
		diags := result.As(t.Context(), &model, basetypes.ObjectAsOptions{})
		require.False(t, diags.HasError())

		require.Equal(t, int64(23), model.Hour.ValueInt64())
		require.Equal(t, int64(0), model.Day.ValueInt64())
	})

	t.Run("float values are properly converted to int64", func(t *testing.T) {
		uw := &management.UpdateWindow{
			Hour: 10.0,
			Day:  5.0,
		}

		result := toUpdateWindowResourceModel(uw)
		require.False(t, result.IsNull())

		var model updateWindowResourceModel
		diags := result.As(t.Context(), &model, basetypes.ObjectAsOptions{})
		require.False(t, diags.HasError())

		require.Equal(t, int64(10), model.Hour.ValueInt64())
		require.Equal(t, int64(5), model.Day.ValueInt64())
	})
}

type fakeWorkspaceGroupGetClient struct {
	management.ClientWithResponsesInterface
	responses []*management.GetV1WorkspaceGroupsWorkspaceGroupIDResponse
	calls     int
}

func (f *fakeWorkspaceGroupGetClient) GetV1WorkspaceGroupsWorkspaceGroupIDWithResponse(
	_ context.Context,
	_ management.WorkspaceGroupID,
	_ *management.GetV1WorkspaceGroupsWorkspaceGroupIDParams,
	_ ...management.RequestEditorFn,
) (*management.GetV1WorkspaceGroupsWorkspaceGroupIDResponse, error) {
	idx := f.calls
	if idx >= len(f.responses) {
		idx = len(f.responses) - 1
	}
	f.calls++

	return f.responses[idx], nil
}

func fakeWorkspaceGroupResponse(code int, wg *management.WorkspaceGroup) *management.GetV1WorkspaceGroupsWorkspaceGroupIDResponse {
	return &management.GetV1WorkspaceGroupsWorkspaceGroupIDResponse{
		HTTPResponse: &http.Response{StatusCode: code},
		JSON200:      wg,
	}
}

func TestWaitForWorkspaceGroupActive(t *testing.T) {
	t.Parallel()

	id := uuid.MustParse("3ca3d359-021d-45ed-86cb-38b8d14ac507")
	pending := &management.WorkspaceGroup{WorkspaceGroupID: id, State: management.WorkspaceGroupStatePENDING}
	active := &management.WorkspaceGroup{WorkspaceGroupID: id, State: management.WorkspaceGroupStateACTIVE}
	failed := &management.WorkspaceGroup{WorkspaceGroupID: id, State: management.WorkspaceGroupStateFAILED}
	terminated := &management.WorkspaceGroup{WorkspaceGroupID: id, State: management.WorkspaceGroupStateTERMINATED}

	t.Run("succeeds after consecutive active readings", func(t *testing.T) {
		t.Parallel()

		client := &fakeWorkspaceGroupGetClient{
			responses: []*management.GetV1WorkspaceGroupsWorkspaceGroupIDResponse{
				fakeWorkspaceGroupResponse(http.StatusOK, active),
			},
		}

		wg, err := waitForWorkspaceGroupActive(t.Context(), client, id, time.Minute)
		require.Nil(t, err)
		require.Equal(t, management.WorkspaceGroupStateACTIVE, wg.State)
		require.Equal(t, config.WorkspaceGroupConsistencyThreshold, client.calls)
	})

	t.Run("restarts count when state flaps", func(t *testing.T) {
		t.Parallel()

		client := &fakeWorkspaceGroupGetClient{
			responses: []*management.GetV1WorkspaceGroupsWorkspaceGroupIDResponse{
				fakeWorkspaceGroupResponse(http.StatusOK, pending),
				fakeWorkspaceGroupResponse(http.StatusOK, active),
				fakeWorkspaceGroupResponse(http.StatusOK, pending),
				fakeWorkspaceGroupResponse(http.StatusOK, active),
			},
		}

		wg, err := waitForWorkspaceGroupActive(t.Context(), client, id, time.Minute)
		require.Nil(t, err)
		require.Equal(t, management.WorkspaceGroupStateACTIVE, wg.State)
		// A single ACTIVE reading followed by PENDING restarts the count.
		require.Equal(t, 3+config.WorkspaceGroupConsistencyThreshold, client.calls)
	})

	t.Run("stops immediately on fatal states", func(t *testing.T) {
		t.Parallel()

		for _, fatal := range []*management.WorkspaceGroup{failed, terminated} {
			client := &fakeWorkspaceGroupGetClient{
				responses: []*management.GetV1WorkspaceGroupsWorkspaceGroupIDResponse{
					fakeWorkspaceGroupResponse(http.StatusOK, fatal),
				},
			}

			_, err := waitForWorkspaceGroupActive(t.Context(), client, id, 5*time.Second)
			require.NotNil(t, err)
			require.Contains(t, err.Detail, string(fatal.State))
			require.Equal(t, 1, client.calls)
		}
	})

	t.Run("stops immediately on auth errors", func(t *testing.T) {
		t.Parallel()

		for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
			client := &fakeWorkspaceGroupGetClient{
				responses: []*management.GetV1WorkspaceGroupsWorkspaceGroupIDResponse{
					fakeWorkspaceGroupResponse(code, nil),
				},
			}

			_, err := waitForWorkspaceGroupActive(t.Context(), client, id, 5*time.Second)
			require.NotNil(t, err)
			require.Equal(t, 1, client.calls)
		}
	})

	t.Run("retries transient errors and empty body", func(t *testing.T) {
		t.Parallel()

		client := &fakeWorkspaceGroupGetClient{
			responses: []*management.GetV1WorkspaceGroupsWorkspaceGroupIDResponse{
				fakeWorkspaceGroupResponse(http.StatusInternalServerError, nil),
				fakeWorkspaceGroupResponse(http.StatusOK, nil),
				fakeWorkspaceGroupResponse(http.StatusOK, active),
			},
		}

		wg, err := waitForWorkspaceGroupActive(t.Context(), client, id, time.Minute)
		require.Nil(t, err)
		require.Equal(t, management.WorkspaceGroupStateACTIVE, wg.State)
		require.Equal(t, 2+config.WorkspaceGroupConsistencyThreshold, client.calls)
	})

	t.Run("times out reporting last observed state", func(t *testing.T) {
		t.Parallel()

		client := &fakeWorkspaceGroupGetClient{
			responses: []*management.GetV1WorkspaceGroupsWorkspaceGroupIDResponse{
				fakeWorkspaceGroupResponse(http.StatusOK, pending),
			},
		}

		_, err := waitForWorkspaceGroupActive(t.Context(), client, id, 200*time.Millisecond)
		require.NotNil(t, err)
		require.Contains(t, err.Detail, string(management.WorkspaceGroupStatePENDING))
	})
}
