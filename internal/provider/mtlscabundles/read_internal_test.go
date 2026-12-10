package mtlscabundles

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/stretchr/testify/require"
)

// TestReadOutcome checks what Read keeps and warns about for each bundle in
// place. It calls Read directly because the acceptance tests cannot see
// warnings.
func TestReadOutcome(t *testing.T) {
	ca1, _ := newTestCAPEM(t, "ca-1")
	other, _ := newTestCAPEM(t, "other")
	id := uuid.MustParse("3ca3d359-021d-45ed-86cb-38b8d14ac507")

	for name, tt := range map[string]struct {
		imported bool
		// inPlace is the bundle GET returns; empty answers 404.
		inPlace string
		// wantBundle is the stored ca_bundle; empty means removed from state.
		wantBundle  string
		wantWarning bool
	}{
		"same bundle":      {inPlace: ca1, wantBundle: ca1},
		"removed":          {},
		"different bundle": {inPlace: other, wantWarning: true},
		"import adopts":    {imported: true, inPlace: other, wantBundle: other},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tt.inPlace == "" {
					w.WriteHeader(http.StatusNotFound)

					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(management.CABundle{State: management.CABundleStateUPLOADED, CaBundle: tt.inPlace})
			}))
			t.Cleanup(server.Close)

			client, err := management.NewClientWithResponses(server.URL)
			require.NoError(t, err)
			r := &mtlsCABundleResource{ClientWithResponsesInterface: client}

			model := mtlsCABundleResourceModel{
				ID:        types.StringValue(id.String()),
				ClusterID: types.StringValue(id.String()),
				CABundle:  types.StringValue(ca1),
			}
			if tt.imported {
				model.ClusterID, model.CABundle = types.StringNull(), types.StringNull()
			}
			state := newState(t, r, model)

			resp := resource.ReadResponse{State: state}
			r.Read(t.Context(), resource.ReadRequest{State: state}, &resp)
			require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics)

			if tt.wantBundle == "" {
				require.True(t, resp.State.Raw.IsNull(), "the resource is removed from state")
			} else {
				var got mtlsCABundleResourceModel
				require.False(t, resp.State.Get(t.Context(), &got).HasError())
				require.Equal(t, tt.wantBundle, got.CABundle.ValueString())
			}

			warnings := resp.Diagnostics.Warnings()
			if !tt.wantWarning {
				require.Empty(t, warnings)

				return
			}
			require.Len(t, warnings, 1)
			require.Equal(t, differentBundleSummary, warnings[0].Summary())
			require.Contains(t, warnings[0].Detail(), "adopts it if ca_bundle holds the same certificates")
			require.Contains(t, warnings[0].Detail(), "terraform import ADDRESS "+id.String())
		})
	}
}

func newState(t *testing.T, r *mtlsCABundleResource, model mtlsCABundleResourceModel) tfsdk.State {
	t.Helper()

	ctx := t.Context()
	var schemaResp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)

	state := tfsdk.State{
		Schema: schemaResp.Schema,
		Raw:    tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil),
	}
	diags := state.Set(ctx, &model)
	require.False(t, diags.HasError(), diags)

	return state
}
