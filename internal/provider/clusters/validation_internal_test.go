package clusters

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
	"github.com/stretchr/testify/require"
)

// planWith returns validClusterPlan changed by mutate.
func planWith(mutate func(*clusterResourceModel)) clusterResourceModel {
	plan := validClusterPlan()
	mutate(&plan)

	return plan
}

// requireErr checks err against want: nil when want is empty, otherwise a
// summary or detail that contains want.
func requireErr(t *testing.T, want string, err *util.SummaryWithDetailError) {
	t.Helper()
	if want == "" {
		require.Nil(t, err)

		return
	}
	require.NotNil(t, err)
	require.Contains(t, err.Summary+"\n"+err.Detail, want)
}

func TestValidateCreateParameters(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*clusterResourceModel)
		want   string
	}{
		"valid":              {mutate: func(*clusterResourceModel) {}},
		"missing project":    {mutate: func(p *clusterResourceModel) { p.ProjectName = types.StringNull() }, want: "Missing project_name"},
		"missing provider":   {mutate: func(p *clusterResourceModel) { p.CloudProvider = types.StringNull() }, want: "Invalid region configuration"},
		"missing region":     {mutate: func(p *clusterResourceModel) { p.CloudProvider, p.RegionName = types.StringNull(), types.StringNull() }, want: "POST /v2/clusters"},
		"preview production": {mutate: func(p *clusterResourceModel) { p.OptInPreviewFeature = types.BoolValue(true) }, want: "NON-PRODUCTION"},
		"preview omitted type": {mutate: func(p *clusterResourceModel) {
			p.OptInPreviewFeature = types.BoolValue(true)
			p.DeploymentType = types.StringNull()
		}, want: "NON-PRODUCTION"},
		"disabled suspend with seconds": {mutate: func(p *clusterResourceModel) { p.AutoSuspend.SuspendAfterSeconds = types.Int64Value(60) }, want: "Invalid auto_suspend configuration."},
		"idle suspend without seconds":  {mutate: func(p *clusterResourceModel) { p.AutoSuspend.SuspendType = types.StringValue("IDLE") }, want: "suspend_after_seconds is required"},
		"scheduled without seconds":     {mutate: func(p *clusterResourceModel) { p.AutoSuspend.SuspendType = types.StringValue("SCHEDULED") }, want: "suspend_after_seconds is required"},
		"idle suspend with seconds": {mutate: func(p *clusterResourceModel) {
			p.AutoSuspend.SuspendType = types.StringValue("IDLE")
			p.AutoSuspend.SuspendAfterSeconds = types.Int64Value(60)
		}},
		"unknown suspend seconds":       {mutate: func(p *clusterResourceModel) { p.AutoSuspend.SuspendAfterSeconds = types.Int64Unknown() }},
		"sensitivity without autoscale": {mutate: func(p *clusterResourceModel) { p.AutoScale.Sensitivity = types.StringValue("HIGH") }, want: "Invalid auto_scale configuration."},
		"unknown autoscale sensitivity": {mutate: func(p *clusterResourceModel) { p.AutoScale.Sensitivity = types.StringUnknown() }},
	} {
		t.Run(name, func(t *testing.T) {
			plan := planWith(tc.mutate)
			requireErr(t, tc.want, validateCreateParameters(&plan))
		})
	}
}

func TestValidatePlannedCreate(t *testing.T) {
	known := validClusterPlan()
	for name, tc := range map[string]struct {
		mutate                     func(*clusterResourceModel)
		configProject, configDType types.String
		want                       string
	}{
		"valid":              {mutate: func(*clusterResourceModel) {}, configProject: known.ProjectName, configDType: known.DeploymentType},
		"omitted project":    {mutate: func(*clusterResourceModel) {}, configProject: types.StringNull(), configDType: known.DeploymentType, want: "Missing project_name"},
		"unknown project":    {mutate: func(p *clusterResourceModel) { p.ProjectName = types.StringUnknown() }, configProject: types.StringUnknown(), configDType: known.DeploymentType},
		"unknown region":     {mutate: func(p *clusterResourceModel) { p.RegionName = types.StringUnknown() }, configProject: known.ProjectName, configDType: known.DeploymentType},
		"missing region":     {mutate: func(p *clusterResourceModel) { p.RegionName = types.StringNull() }, configProject: known.ProjectName, configDType: known.DeploymentType, want: "Invalid region configuration"},
		"preview production": {mutate: func(p *clusterResourceModel) { p.OptInPreviewFeature = types.BoolValue(true) }, configProject: known.ProjectName, configDType: known.DeploymentType, want: "NON-PRODUCTION"},
		"preview type unknown": {mutate: func(p *clusterResourceModel) {
			p.OptInPreviewFeature = types.BoolValue(true)
			p.DeploymentType = types.StringUnknown()
		}, configProject: known.ProjectName, configDType: types.StringUnknown()},
		// An omitted deployment type is unknown in the plan but means PRODUCTION.
		"preview type omitted": {mutate: func(p *clusterResourceModel) {
			p.OptInPreviewFeature = types.BoolValue(true)
			p.DeploymentType = types.StringUnknown()
		}, configProject: known.ProjectName, configDType: types.StringNull(), want: "NON-PRODUCTION"},
		// A known-bad scale still fails when another create input is not yet known.
		"bad scale, unknown project": {mutate: func(p *clusterResourceModel) {
			p.AutoScale.Sensitivity = types.StringValue("HIGH")
			p.ProjectName = types.StringUnknown()
		}, configProject: known.ProjectName, configDType: known.DeploymentType, want: "Invalid auto_scale configuration."},
		"unknown scale factor": {mutate: func(p *clusterResourceModel) {
			p.AutoScale.MaxScaleFactor = types.Float32Unknown()
			p.AutoScale.Sensitivity = types.StringValue("HIGH")
		}, configProject: known.ProjectName, configDType: known.DeploymentType},
	} {
		t.Run(name, func(t *testing.T) {
			plan := planWith(tc.mutate)
			requireErr(t, tc.want, validatePlannedCreate(&plan, tc.configProject, tc.configDType))
		})
	}
}

func TestValidateModify(t *testing.T) {
	for name, tc := range map[string]struct {
		state, plan func(*clusterResourceModel)
		check       func(plan, state *clusterResourceModel) *util.SummaryWithDetailError
		want        string
	}{
		"project unchanged":     {check: validateModifyProjectName},
		"project unset in plan": {plan: func(p *clusterResourceModel) { p.ProjectName = types.StringNull() }, check: validateModifyProjectName},
		"project unknown":       {plan: func(p *clusterResourceModel) { p.ProjectName = types.StringUnknown() }, check: validateModifyProjectName},
		"project set from null": {state: func(s *clusterResourceModel) { s.ProjectName = types.StringNull() }, check: validateModifyProjectName, want: "Cannot update cluster project_name"},
		"project changed":       {state: func(s *clusterResourceModel) { s.ProjectName = types.StringValue("Other Project") }, check: validateModifyProjectName, want: "Other Project"},
		"expires_at unchanged":  {check: validateModifyExpiresAt},
		"expires_at changed": {
			state: func(s *clusterResourceModel) { s.ExpiresAt = types.StringValue("2221-01-02T15:04:05Z") },
			plan:  func(p *clusterResourceModel) { p.ExpiresAt = types.StringValue("2222-01-02T15:04:05Z") },
			check: validateModifyExpiresAt, want: "Cannot change cluster expires_at",
		},
		"expires_at removed": {
			state: func(s *clusterResourceModel) { s.ExpiresAt = types.StringValue("2221-01-02T15:04:05Z") },
			check: validateModifyExpiresAt, want: "Cannot change cluster expires_at",
		},
		// Import stores the normalized API timestamp. Another RFC3339 spelling of that
		// instant is not a change, so it must not block a later update.
		"expires_at fractional spelling": {
			state: func(s *clusterResourceModel) { s.ExpiresAt = types.StringValue("2222-01-01T00:00:00.123Z") },
			plan:  func(p *clusterResourceModel) { p.ExpiresAt = types.StringValue("2222-01-01T00:00:00.123000Z") },
			check: validateModifyExpiresAt,
		},
		"expires_at zero fraction": {
			state: func(s *clusterResourceModel) { s.ExpiresAt = types.StringValue("2222-01-01T00:00:00Z") },
			plan:  func(p *clusterResourceModel) { p.ExpiresAt = types.StringValue("2222-01-01T00:00:00.000Z") },
			check: validateModifyExpiresAt,
		},
		"no change": {check: flip(validateSuspendedAndConfigChanges)},
		"suspend with resize": {
			plan:  func(p *clusterResourceModel) { p.Suspended, p.Size = types.BoolValue(true), types.StringValue("S-1") },
			check: flip(validateSuspendedAndConfigChanges), want: "suspension state",
		},
		"resize while suspended": {
			state: func(s *clusterResourceModel) { s.Suspended = types.BoolValue(true) },
			plan:  func(p *clusterResourceModel) { p.Suspended, p.Size = types.BoolValue(true), types.StringValue("S-1") },
			check: flip(validateSuspendedAndConfigChanges), want: "suspended cluster",
		},
		"update with bad scale": {
			plan:  func(p *clusterResourceModel) { p.AutoScale.Sensitivity = types.StringValue("HIGH") },
			check: flip(validateSuspendedAndConfigChanges), want: "Invalid auto_scale configuration.",
		},
		"update with bad suspend": {
			plan:  func(p *clusterResourceModel) { p.AutoSuspend.SuspendAfterSeconds = types.Int64Value(10) },
			check: flip(validateSuspendedAndConfigChanges), want: "Invalid auto_suspend configuration.",
		},
		// Unknown values are checked again during apply, once they are known.
		"suspend with unknown size": {
			plan: func(p *clusterResourceModel) {
				p.Suspended = types.BoolValue(true)
				p.Size = types.StringUnknown()
			},
			check: flip(validateSuspendedAndConfigChanges),
		},
		"resize with unknown suspended": {
			plan: func(p *clusterResourceModel) {
				p.Suspended = types.BoolUnknown()
				p.Size = types.StringValue("S-1")
			},
			check: flip(validateSuspendedAndConfigChanges),
		},
		"unknown size while suspended": {
			state: func(s *clusterResourceModel) { s.Suspended = types.BoolValue(true) },
			plan: func(p *clusterResourceModel) {
				p.Suspended = types.BoolValue(true)
				p.Size = types.StringUnknown()
			},
			check: flip(validateSuspendedAndConfigChanges),
		},
	} {
		t.Run(name, func(t *testing.T) {
			noop := func(*clusterResourceModel) {}
			if tc.state == nil {
				tc.state = noop
			}
			if tc.plan == nil {
				tc.plan = noop
			}
			state, plan := planWith(tc.state), planWith(tc.plan)
			requireErr(t, tc.want, tc.check(&plan, &state))
		})
	}
}

// flip adapts a (state, plan) check to the (plan, state) order of the table above.
func flip(f func(state, plan *clusterResourceModel) *util.SummaryWithDetailError) func(plan, state *clusterResourceModel) *util.SummaryWithDetailError {
	return func(plan, state *clusterResourceModel) *util.SummaryWithDetailError { return f(state, plan) }
}

func TestHasGeneralConfigChanged(t *testing.T) {
	ab := []types.String{types.StringValue("10.0.0.0/8"), types.StringValue("192.168.0.0/16")}
	ba := []types.String{types.StringValue("192.168.0.0/16"), types.StringValue("10.0.0.0/8")}
	for name, tc := range map[string]struct {
		state, plan func(*clusterResourceModel)
		want        bool
	}{
		"same": {},
		"equivalent expires_at": {
			state: func(s *clusterResourceModel) { s.ExpiresAt = types.StringValue("2222-01-01T00:00:00.123Z") },
			plan:  func(p *clusterResourceModel) { p.ExpiresAt = types.StringValue("2222-01-01T00:00:00.123000Z") },
		},
		"different expires_at": {
			state: func(s *clusterResourceModel) { s.ExpiresAt = types.StringValue("2222-01-01T00:00:00.123Z") },
			plan:  func(p *clusterResourceModel) { p.ExpiresAt = types.StringValue("2223-01-01T00:00:00Z") },
			want:  true,
		},
		"admin password only": {plan: func(p *clusterResourceModel) { p.AdminPassword = types.StringValue("another-generated-pw") }},
		"firewall ranges":     {plan: func(p *clusterResourceModel) { p.FirewallRanges = ab[:1] }, want: true},
		"reordered ranges":    {state: func(s *clusterResourceModel) { s.FirewallRanges = ab }, plan: func(p *clusterResourceModel) { p.FirewallRanges = ba }},
		"unknown firewall range": {plan: func(p *clusterResourceModel) {
			p.FirewallRanges = []types.String{types.StringValue("10.0.0.0/8"), types.StringUnknown()}
		}},
		"unknown update window": {state: func(s *clusterResourceModel) { s.UpdateWindow = types.ObjectUnknown(updateWindowAttrTypes) }},
		"size":                  {plan: func(p *clusterResourceModel) { p.Size = types.StringValue("S-1") }, want: true},
		"unknown size":          {plan: func(p *clusterResourceModel) { p.Size = types.StringUnknown() }},
		"auto suspend":          {plan: func(p *clusterResourceModel) { p.AutoSuspend.SuspendType = types.StringValue("IDLE") }, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			noop := func(*clusterResourceModel) {}
			if tc.state == nil {
				tc.state = noop
			}
			if tc.plan == nil {
				tc.plan = noop
			}
			require.Equal(t, tc.want, hasGeneralConfigChanged(planWith(tc.state), planWith(tc.plan)))
		})
	}
}

func TestToClusterResourceModel(t *testing.T) {
	createdAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clusterID := uuid.MustParse("283d4b0d-b0d6-485a-bc2d-a763c523c68a")
	apiExpiresAt := "2222-01-01 00:00:00.123 +0000 UTC"
	configuredExpiresAt := "2222-01-01T00:00:00.123000Z"
	model := toClusterResourceModel(management.Cluster{
		Name:      "cluster",
		ClusterID: &clusterID,
		CreatedAt: &createdAt,
		ExpiresAt: &apiExpiresAt,
		AutoSuspend: &management.AutoSuspend{
			SuspendType:      util.Ptr(management.AutoSuspendSuspendTypeIDLE),
			IdleAfterSeconds: util.Ptr(120),
		},
		AutoScale: &management.AutoScale{
			MaxScaleFactor: util.Ptr[float32](2),
			Sensitivity:    util.Ptr(management.LOW),
		},
		UpdateWindow:  &management.UpdateWindow{Hour: 6, Day: 2},
		AdminPassword: util.Ptr("from-api"),
	}, "secret", clusterResourceModel{ExpiresAt: types.StringValue(configuredExpiresAt)}, types.StringValue("Standard Project"))
	require.Equal(t, "from-api", model.AdminPassword.ValueString())
	require.Equal(t, clusterID.String(), model.ID.ValueString())
	require.Equal(t, configuredExpiresAt, model.ExpiresAt.ValueString())
	require.Equal(t, string(management.ClusterDeploymentTypePRODUCTION), model.DeploymentType.ValueString())
	require.True(t, model.Size.IsNull())
	require.Equal(t, int64(120), model.AutoSuspend.SuspendAfterSeconds.ValueInt64())
	require.Equal(t, float32(2), model.AutoScale.MaxScaleFactor.ValueFloat32())
	require.Equal(t, string(management.LOW), model.AutoScale.Sensitivity.ValueString())
	require.Equal(t, int64(6), model.UpdateWindow.Attributes()["hour"].(types.Int64).ValueInt64())

	nonProduction := management.ClusterDeploymentTypeNONPRODUCTION
	explicit := toClusterResourceModel(management.Cluster{DeploymentType: &nonProduction}, "",
		clusterResourceModel{DeploymentType: types.StringValue("PRODUCTION")}, types.StringNull())
	require.Equal(t, string(nonProduction), explicit.DeploymentType.ValueString())
	require.True(t, explicit.AdminPassword.IsNull())
	require.True(t, explicit.UpdateWindow.IsNull())

	kept := toClusterResourceModel(management.Cluster{}, "kept-secret", clusterResourceModel{}, types.StringNull())
	require.Equal(t, "kept-secret", kept.AdminPassword.ValueString())
	require.False(t, kept.Kai.ValueBool())

	// Fields the response omits keep the planned value, so apply matches the plan.
	planned := clusterResourceModel{DeploymentType: types.StringValue(string(nonProduction)), Kai: types.BoolValue(true)}
	omitted := toClusterResourceModel(management.Cluster{}, "", planned, types.StringNull())
	require.Equal(t, string(nonProduction), omitted.DeploymentType.ValueString())
	require.True(t, omitted.Kai.ValueBool())

	// A value the API returns wins over the plan.
	require.False(t, toClusterResourceModel(management.Cluster{Kai: util.Ptr(false)}, "", planned, types.StringNull()).Kai.ValueBool())
}

func TestStateConverters(t *testing.T) {
	require.True(t, normalizeCloudProvider(nil).IsNull())
	require.Equal(t, "AWS", normalizeCloudProvider(util.Ptr(management.CloudProviderAWS)).ValueString())
	require.Equal(t, "DigitalOcean", normalizeCloudProvider(util.Ptr(management.CloudProvider("DigitalOcean"))).ValueString())

	for name, tc := range map[string]struct {
		in          *management.AutoSuspend
		wantType    string
		wantSeconds types.Int64
	}{
		"omitted":   {wantType: "DISABLED", wantSeconds: types.Int64Null()},
		"disabled":  {in: &management.AutoSuspend{SuspendType: util.Ptr(management.AutoSuspendSuspendTypeDISABLED)}, wantType: "DISABLED", wantSeconds: types.Int64Null()},
		"scheduled": {in: &management.AutoSuspend{SuspendType: util.Ptr(management.AutoSuspendSuspendTypeSCHEDULED), ScheduledAfterSeconds: util.Ptr(30)}, wantType: "SCHEDULED", wantSeconds: types.Int64Value(30)},
	} {
		got := toAutoSuspendResourceModel(management.Cluster{AutoSuspend: tc.in})
		require.Equal(t, tc.wantType, got.SuspendType.ValueString(), name)
		require.Equal(t, tc.wantSeconds, got.SuspendAfterSeconds, name)
	}

	for name, tc := range map[string]struct {
		in              *management.AutoScale
		wantFactor      float32
		wantSensitivity management.AutoScaleSensitivity
	}{
		"factor only":         {in: &management.AutoScale{MaxScaleFactor: util.Ptr[float32](1)}, wantFactor: scaleX1, wantSensitivity: management.NORMAL},
		"sensitivity only":    {in: &management.AutoScale{Sensitivity: util.Ptr(management.LOW)}, wantFactor: scaleX1, wantSensitivity: management.NORMAL},
		"disabled after high": {in: &management.AutoScale{MaxScaleFactor: util.Ptr[float32](1), Sensitivity: util.Ptr(management.HIGH)}, wantFactor: scaleX1, wantSensitivity: management.NORMAL},
		"scaled":              {in: &management.AutoScale{MaxScaleFactor: util.Ptr[float32](2), Sensitivity: util.Ptr(management.LOW)}, wantFactor: scaleX2, wantSensitivity: management.LOW},
	} {
		got := toAutoScaleResourceModel(management.Cluster{AutoScale: tc.in})
		require.Equal(t, tc.wantFactor, got.MaxScaleFactor.ValueFloat32(), name)
		require.Equal(t, string(tc.wantSensitivity), got.Sensitivity.ValueString(), name)
	}

	require.Nil(t, int64ToIntPtr(types.Int64Null()))
	require.Nil(t, int64ToIntPtr(types.Int64Unknown()))
	require.Equal(t, 4, *int64ToIntPtr(types.Int64Value(4)))
	require.True(t, intPtrToInt64(nil).IsNull())
	require.Equal(t, int64(4), intPtrToInt64(util.Ptr(4)).ValueInt64())
}

func TestClusterPlanConverters(t *testing.T) {
	require.Nil(t, toAutoScale(validClusterPlan()).Sensitivity)

	scaled := planWith(func(p *clusterResourceModel) {
		p.AutoScale.MaxScaleFactor = types.Float32Value(2)
		p.AutoScale.Sensitivity = types.StringValue(string(management.LOW))
	})
	require.Equal(t, management.LOW, *toAutoScale(scaled).Sensitivity)
	require.Equal(t, float32(2), *toCreateAutoScale(scaled).MaxScaleFactor)

	idle := planWith(func(p *clusterResourceModel) {
		p.AutoSuspend.SuspendType = types.StringValue(string(management.AutoSuspendSuspendTypeIDLE))
		p.AutoSuspend.SuspendAfterSeconds = types.Int64Value(90)
	})
	require.Equal(t, 90, *toAutoSuspend(idle).IdleAfterSeconds)

	scheduled := planWith(func(p *clusterResourceModel) {
		p.AutoSuspend.SuspendType = types.StringValue(string(management.AutoSuspendSuspendTypeSCHEDULED))
		p.AutoSuspend.SuspendAfterSeconds = types.Int64Value(30)
	})
	require.Equal(t, 30, *toAutoSuspend(scheduled).ScheduledAfterSeconds)

	window := types.ObjectValueMust(updateWindowAttrTypes, map[string]attr.Value{
		"hour": types.Int64Value(6),
		"day":  types.Int64Value(2),
	})
	require.Equal(t, &management.UpdateWindow{Hour: 6, Day: 2}, toManagementUpdateWindow(window))
	require.Nil(t, toManagementUpdateWindow(types.ObjectNull(updateWindowAttrTypes)))
	require.Nil(t, toManagementUpdateWindow(types.ObjectUnknown(updateWindowAttrTypes)))
}

func TestResolveProjectNameByID(t *testing.T) {
	projectID := uuid.MustParse("dddddddd-dddd-dddd-dddd-dddddddddddd")
	otherID := uuid.MustParse("eeeeeeee-eeee-eeee-eeee-eeeeeeeeeeee")

	okClient := projectClient(t, http.StatusOK, []management.Project{{Name: "Standard Project", ProjectID: projectID}})
	got, err := resolveProjectNameByID(t.Context(), okClient, projectID)
	require.Nil(t, err)
	require.Equal(t, "Standard Project", got.ValueString())

	missing, err := resolveProjectNameByID(t.Context(), okClient, otherID)
	require.Nil(t, err)
	require.True(t, missing.IsNull())

	_, err = resolveProjectNameByID(t.Context(), projectClient(t, http.StatusInternalServerError, nil), projectID)
	require.NotNil(t, err)
}

// TestRefreshProjectNameFollowsRename reads the current project name on every
// refresh, and keeps the stored name when the project list omits that ID.
func TestRefreshProjectNameFollowsRename(t *testing.T) {
	ctx := t.Context()
	projectID := uuid.MustParse("dddddddd-dddd-dddd-dddd-dddddddddddd")
	clusterID := uuid.MustParse("283d4b0d-b0d6-485a-bc2d-a763c523c68a")
	r := &clusterResource{}
	schemaResp := &resource.SchemaResponse{}
	r.Schema(ctx, resource.SchemaRequest{}, schemaResp)

	state := validClusterPlan()
	state.ID = types.StringValue(clusterID.String())
	state.ProjectName = types.StringValue("Old Name")
	cluster := management.Cluster{
		Name:      "cluster",
		ClusterID: &clusterID,
		ProjectID: projectID,
		State:     util.Ptr(management.ClusterStateACTIVE),
	}

	t.Run("renamed project", func(t *testing.T) {
		r.ClientWithResponsesInterface = projectClient(t, http.StatusOK, []management.Project{{
			Name: "Renamed Project", ProjectID: projectID,
		}})
		resp := newReadResponse(t, ctx, schemaResp.Schema)
		r.setRefreshedClusterState(ctx, resp, state, cluster, management.ClusterStateACTIVE)
		require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics)
		require.Equal(t, "Renamed Project", refreshedProjectName(t, ctx, resp))
	})

	t.Run("missing project keeps the stored name", func(t *testing.T) {
		r.ClientWithResponsesInterface = projectClient(t, http.StatusOK, []management.Project{})
		resp := newReadResponse(t, ctx, schemaResp.Schema)
		r.setRefreshedClusterState(ctx, resp, state, cluster, management.ClusterStateACTIVE)
		require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics)
		require.Equal(t, "Old Name", refreshedProjectName(t, ctx, resp))
	})

	t.Run("projects api error", func(t *testing.T) {
		r.ClientWithResponsesInterface = projectClient(t, http.StatusInternalServerError, nil)
		resp := newReadResponse(t, ctx, schemaResp.Schema)
		r.setRefreshedClusterState(ctx, resp, state, cluster, management.ClusterStateACTIVE)
		require.True(t, resp.Diagnostics.HasError())
	})
}

// newReadResponse is an empty state ready for setRefreshedClusterState to fill.
func newReadResponse(t *testing.T, ctx context.Context, s schema.Schema) *resource.ReadResponse {
	t.Helper()

	return &resource.ReadResponse{
		State: tfsdk.State{
			Schema: s,
			Raw:    tftypes.NewValue(s.Type().TerraformType(ctx), nil),
		},
	}
}

// refreshedProjectName reads project_name back from a refresh response.
func refreshedProjectName(t *testing.T, ctx context.Context, resp *resource.ReadResponse) string {
	t.Helper()

	var got clusterResourceModel
	require.False(t, resp.State.Get(ctx, &got).HasError())

	return got.ProjectName.ValueString()
}

// projectClient returns a Management API client that serves the given projects.
func projectClient(t *testing.T, status int, projects []management.Project) *management.ClientWithResponses {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if projects == nil {
			return
		}
		body, err := json.Marshal(projects)
		require.NoError(t, err)
		_, err = w.Write(body)
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	client, err := management.NewClientWithResponses(server.URL)
	require.NoError(t, err)

	return client
}

func validClusterPlan() clusterResourceModel {
	return clusterResourceModel{
		Name:                types.StringValue("cluster"),
		ProjectName:         types.StringValue("Standard Project"),
		Size:                types.StringValue("S-00"),
		ScaleFactor:         types.Float32Value(1),
		CacheConfig:         types.Float32Value(1),
		Suspended:           types.BoolValue(false),
		Kai:                 types.BoolValue(false),
		AdminPassword:       types.StringValue("mockPassword193!"),
		FirewallRanges:      []types.String{types.StringValue("0.0.0.0/0")},
		ExpiresAt:           types.StringNull(),
		CloudProvider:       types.StringValue("AWS"),
		RegionName:          types.StringValue("us-east-1"),
		DeploymentType:      types.StringValue(string(management.ClusterDeploymentTypePRODUCTION)),
		OptInPreviewFeature: types.BoolValue(false),
		AutoScale: &autoScaleResourceModel{
			MaxScaleFactor: types.Float32Value(1),
			Sensitivity:    types.StringValue(string(management.NORMAL)),
		},
		AutoSuspend: &autoSuspendResourceModel{
			SuspendAfterSeconds: types.Int64Null(),
			SuspendType:         types.StringValue(string(management.AutoSuspendSuspendTypeDISABLED)),
		},
		UpdateWindow: types.ObjectNull(updateWindowAttrTypes),
	}
}

// TestModifyPlanUnknownValues does not treat a value that is not known yet as a change.
func TestModifyPlanUnknownValues(t *testing.T) {
	require.False(t, changedKnown(types.StringUnknown(), types.StringValue("cluster")))
	require.False(t, changedKnown(types.StringValue("cluster"), types.StringValue("cluster")))
	require.True(t, changedKnown(types.StringValue("renamed"), types.StringValue("cluster")))

	plan := validClusterPlan()
	state := validClusterPlan()
	plan.ProjectName = types.StringUnknown()
	require.Nil(t, validateModifyProjectName(&plan, &state))

	deploymentType, known := effectiveDeploymentType(types.StringUnknown())
	require.False(t, known)
	require.Empty(t, deploymentType)
	deploymentType, known = effectiveDeploymentType(types.StringNull())
	require.True(t, known)
	require.Equal(t, string(management.ClusterDeploymentTypePRODUCTION), deploymentType)
}

// TestModifyPlanUnknownNestedBlock skips plan checks while auto_suspend is unknown
// instead of failing to decode the plan.
func TestModifyPlanUnknownNestedBlock(t *testing.T) {
	ctx := t.Context()
	r := &clusterResource{}
	schemaResp := &resource.SchemaResponse{}
	r.Schema(ctx, resource.SchemaRequest{}, schemaResp)
	s := schemaResp.Schema

	plan := tfsdk.Plan{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
	model := validClusterPlan()
	model.ID = types.StringUnknown()
	model.GroupID = types.StringUnknown()
	model.OutboundAllowList = types.StringUnknown()
	model.Endpoint = types.StringUnknown()
	model.CreatedAt = types.StringUnknown()
	model.MultiAZ = types.BoolValue(false)
	model.UpdateWindow = types.ObjectUnknown(updateWindowAttrTypes)
	require.False(t, plan.Set(ctx, &model).HasError())

	unknown, diags := hasUnknownNestedBlock(ctx, plan)
	require.False(t, diags.HasError())
	require.False(t, unknown)

	autoSuspendType := s.Attributes["auto_suspend"].GetType().(types.ObjectType)
	require.False(t, plan.SetAttribute(ctx, path.Root("auto_suspend"), types.ObjectUnknown(autoSuspendType.AttrTypes)).HasError())

	unknown, diags = hasUnknownNestedBlock(ctx, plan)
	require.False(t, diags.HasError())
	require.True(t, unknown)

	// Decoding this plan into the model fails, which is why ModifyPlan checks first.
	var decoded clusterResourceModel
	require.True(t, plan.Get(ctx, &decoded).HasError())

	resp := &resource.ModifyPlanResponse{Plan: plan}
	r.ModifyPlan(ctx, resource.ModifyPlanRequest{
		Plan:   plan,
		State:  tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)},
		Config: tfsdk.Config{Schema: s, Raw: plan.Raw},
	}, resp)
	require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics)
}

// TestModifyPlanUnknownFirewallRanges skips plan checks while the allowlist is an
// unknown list instead of failing to decode it into a Go slice.
func TestModifyPlanUnknownFirewallRanges(t *testing.T) {
	ctx := t.Context()
	r := &clusterResource{}
	schemaResp := &resource.SchemaResponse{}
	r.Schema(ctx, resource.SchemaRequest{}, schemaResp)
	s := schemaResp.Schema

	plan := tfsdk.Plan{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
	model := validClusterPlan()
	model.ID = types.StringUnknown()
	model.GroupID = types.StringUnknown()
	model.OutboundAllowList = types.StringUnknown()
	model.Endpoint = types.StringUnknown()
	model.CreatedAt = types.StringUnknown()
	model.MultiAZ = types.BoolValue(false)
	model.UpdateWindow = types.ObjectUnknown(updateWindowAttrTypes)
	require.False(t, plan.Set(ctx, &model).HasError())
	require.False(t, plan.SetAttribute(ctx, path.Root("firewall_ranges"), types.ListUnknown(types.StringType)).HasError())

	unknown, diags := hasUnknownFirewallRanges(ctx, plan)
	require.False(t, diags.HasError())
	require.True(t, unknown)

	var decoded clusterResourceModel
	require.True(t, plan.Get(ctx, &decoded).HasError())

	resp := &resource.ModifyPlanResponse{Plan: plan}
	r.ModifyPlan(ctx, resource.ModifyPlanRequest{
		Plan:   plan,
		State:  tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)},
		Config: tfsdk.Config{Schema: s, Raw: plan.Raw},
	}, resp)
	require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics)
}

// TestModifyPlanLeavesOmittedSuspensionUnknown lets an omitted suspended follow the
// cluster when other settings may change, including a setting not known until
// apply: Terraform's final plan cannot turn a known value into an unknown one. An
// explicit value, and an omitted value when nothing else changes, stay as planned.
// A suspended cluster still cannot be resized.
func TestModifyPlanLeavesOmittedSuspensionUnknown(t *testing.T) {
	ctx := t.Context()
	schemaResp := &resource.SchemaResponse{}
	(&clusterResource{}).Schema(ctx, resource.SchemaRequest{}, schemaResp)
	s := schemaResp.Schema

	stored := validClusterPlan()
	stored.ID = types.StringValue("283d4b0d-b0d6-485a-bc2d-a763c523c68a")
	stored.GroupID = types.StringValue("group")
	stored.OutboundAllowList = types.StringValue("outbound")
	stored.Endpoint = types.StringValue("endpoint")
	stored.CreatedAt = types.StringValue("2026-01-01T00:00:00Z")
	stored.MultiAZ = types.BoolValue(false)
	stored.UpdateWindow = types.ObjectNull(updateWindowAttrTypes)
	stored.FirewallRanges = []types.String{types.StringValue("10.0.0.0/8")}

	resize := func(m *clusterResourceModel) { m.Size = types.StringValue("S-1") }
	for name, tc := range map[string]struct {
		stateSuspended  types.Bool
		mutate          func(*clusterResourceModel)
		mutateRaw       func(*tfsdk.Plan)
		configSuspended types.Bool
		wantUnknown     bool
		wantErr         string
	}{
		"omitted while resizing": {
			stateSuspended:  types.BoolValue(false),
			mutate:          resize,
			configSuspended: types.BoolNull(),
			wantUnknown:     true,
		},
		"explicit false while resizing": {
			stateSuspended:  types.BoolValue(false),
			mutate:          resize,
			configSuspended: types.BoolValue(false),
		},
		"omitted with no other change": {
			stateSuspended:  types.BoolValue(false),
			configSuspended: types.BoolNull(),
		},
		"resize while suspended": {
			stateSuspended:  types.BoolValue(true),
			mutate:          resize,
			configSuspended: types.BoolNull(),
			wantErr:         "suspended cluster",
		},
		"omitted with unknown size": {
			stateSuspended:  types.BoolValue(false),
			mutate:          func(m *clusterResourceModel) { m.Size = types.StringUnknown() },
			configSuspended: types.BoolNull(),
			wantUnknown:     true,
		},
		"omitted with unknown firewall range": {
			stateSuspended: types.BoolValue(false),
			mutate: func(m *clusterResourceModel) {
				m.FirewallRanges = []types.String{types.StringValue("10.0.0.0/8"), types.StringUnknown()}
			},
			configSuspended: types.BoolNull(),
			wantUnknown:     true,
		},
		"omitted with unknown firewall_ranges list": {
			stateSuspended: types.BoolValue(false),
			mutateRaw: func(p *tfsdk.Plan) {
				require.False(t, p.SetAttribute(ctx, path.Root("firewall_ranges"), types.ListUnknown(types.StringType)).HasError())
			},
			configSuspended: types.BoolNull(),
			wantUnknown:     true,
		},
		"omitted with unknown auto_suspend block": {
			stateSuspended: types.BoolValue(false),
			mutateRaw: func(p *tfsdk.Plan) {
				var block types.Object
				require.False(t, p.GetAttribute(ctx, path.Root("auto_suspend"), &block).HasError())
				require.False(t, p.SetAttribute(ctx, path.Root("auto_suspend"), types.ObjectUnknown(block.AttributeTypes(ctx))).HasError())
			},
			configSuspended: types.BoolNull(),
			wantUnknown:     true,
		},
		"explicit false with unknown size": {
			stateSuspended:  types.BoolValue(false),
			mutate:          func(m *clusterResourceModel) { m.Size = types.StringUnknown() },
			configSuspended: types.BoolValue(false),
		},
	} {
		t.Run(name, func(t *testing.T) {
			stateModel := stored
			stateModel.Suspended = tc.stateSuspended
			state := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
			require.False(t, state.Set(ctx, &stateModel).HasError())

			// UseStateForUnknown has already copied the refreshed status into the plan.
			planned := stateModel
			if tc.mutate != nil {
				tc.mutate(&planned)
			}
			plan := tfsdk.Plan{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
			require.False(t, plan.Set(ctx, &planned).HasError())
			if tc.mutateRaw != nil {
				tc.mutateRaw(&plan)
			}

			// Config has no Set. A plan holds the same tftypes value.
			configValue := tfsdk.Plan{Schema: s, Raw: plan.Raw.Copy()}
			require.False(t, configValue.SetAttribute(ctx, path.Root("suspended"), tc.configSuspended).HasError())
			cfg := tfsdk.Config{Schema: s, Raw: configValue.Raw}

			resp := &resource.ModifyPlanResponse{Plan: plan}
			(&clusterResource{}).ModifyPlan(ctx, resource.ModifyPlanRequest{
				Plan:   plan,
				State:  state,
				Config: cfg,
			}, resp)
			if tc.wantErr != "" {
				require.True(t, resp.Diagnostics.HasError())
				diag := resp.Diagnostics.Errors()[0]
				require.Contains(t, diag.Summary()+"\n"+diag.Detail(), tc.wantErr)

				return
			}
			require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics)

			var got types.Bool
			require.False(t, resp.Plan.GetAttribute(ctx, path.Root("suspended"), &got).HasError())
			require.Equal(t, tc.wantUnknown, got.IsUnknown())
			if !tc.wantUnknown {
				require.Equal(t, tc.stateSuspended, got)
			}
		})
	}
}

// TestModifyPlanUpdateWithUnknownFirewallRange plans an update for an existing
// cluster whose allowlist adds a range known only after apply, for example
// concat(var.firewall_ranges, [aws_eip.this.public_ip]).
func TestModifyPlanUpdateWithUnknownFirewallRange(t *testing.T) {
	ctx := t.Context()
	r := &clusterResource{}
	schemaResp := &resource.SchemaResponse{}
	r.Schema(ctx, resource.SchemaRequest{}, schemaResp)
	s := schemaResp.Schema

	stored := validClusterPlan()
	stored.ID = types.StringValue("283d4b0d-b0d6-485a-bc2d-a763c523c68a")
	stored.GroupID = types.StringValue("group")
	stored.OutboundAllowList = types.StringValue("outbound")
	stored.Endpoint = types.StringValue("endpoint")
	stored.CreatedAt = types.StringValue("2026-01-01T00:00:00Z")
	stored.MultiAZ = types.BoolValue(false)
	stored.UpdateWindow = types.ObjectNull(updateWindowAttrTypes)
	stored.FirewallRanges = []types.String{types.StringValue("10.0.0.0/8")}
	state := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
	require.False(t, state.Set(ctx, &stored).HasError())

	planned := stored
	planned.FirewallRanges = []types.String{types.StringValue("10.0.0.0/8"), types.StringUnknown()}
	plan := tfsdk.Plan{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
	require.False(t, plan.Set(ctx, &planned).HasError())

	resp := &resource.ModifyPlanResponse{Plan: plan}
	r.ModifyPlan(ctx, resource.ModifyPlanRequest{
		Plan:   plan,
		State:  state,
		Config: tfsdk.Config{Schema: s, Raw: plan.Raw},
	}, resp)
	require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics)
}

// TestEndpointForState keeps the stored endpoint when a response omits it, so an
// update that planned the endpoint from state stores the same value.
func TestEndpointForState(t *testing.T) {
	for name, tc := range map[string]struct {
		api   *string
		prior types.String
		want  types.String
	}{
		"api value":             {api: util.Ptr("new.example"), prior: types.StringValue("old.example"), want: types.StringValue("new.example")},
		"omitted keeps prior":   {prior: types.StringValue("old.example"), want: types.StringValue("old.example")},
		"omitted unknown prior": {prior: types.StringUnknown(), want: types.StringNull()},
		"omitted null prior":    {prior: types.StringNull(), want: types.StringNull()},
	} {
		require.Equal(t, tc.want, endpointForState(tc.api, tc.prior), name)
	}
}

// TestToClusterResourceModelCmekID stores both API spellings of "no CMEK" as
// null, whatever the prior state held.
func TestToClusterResourceModelCmekID(t *testing.T) {
	prior := clusterResourceModel{CmekID: types.StringValue("key-1")}
	for name, tc := range map[string]struct {
		api  *string
		want types.String
	}{
		"key":   {api: util.Ptr("key-2"), want: types.StringValue("key-2")},
		"empty": {api: util.Ptr(""), want: types.StringNull()},
		"null":  {want: types.StringNull()},
	} {
		got := toClusterResourceModel(management.Cluster{CmekID: tc.api}, "", prior, types.StringNull())
		require.Equal(t, tc.want, got.CmekID, name)
	}
}

// TestModifyPlanKeepsNullCmekID plans an omitted cmek_id as null during an
// update of a cluster without a CMEK, so the plan does not suggest a new key.
func TestModifyPlanKeepsNullCmekID(t *testing.T) {
	ctx := t.Context()
	schemaResp := &resource.SchemaResponse{}
	(&clusterResource{}).Schema(ctx, resource.SchemaRequest{}, schemaResp)
	s := schemaResp.Schema

	stored := validClusterPlan()
	stored.ID = types.StringValue("283d4b0d-b0d6-485a-bc2d-a763c523c68a")
	stored.MultiAZ = types.BoolValue(false)
	stored.CmekID = types.StringNull()

	for name, tc := range map[string]struct {
		stateCmek, configCmek types.String
		wantUnknown           bool
		wantErr               string
	}{
		"omitted":                 {stateCmek: types.StringNull(), configCmek: types.StringNull()},
		"configured unknown":      {stateCmek: types.StringNull(), configCmek: types.StringUnknown(), wantUnknown: true},
		"omitted with stored key": {stateCmek: types.StringValue("key-1"), configCmek: types.StringNull(), wantUnknown: true},
	} {
		t.Run(name, func(t *testing.T) {
			stateModel := stored
			stateModel.CmekID = tc.stateCmek
			state := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
			require.False(t, state.Set(ctx, &stateModel).HasError())

			// The framework marks an omitted computed value unknown when the
			// resource has another change, here a resize.
			planned := stateModel
			planned.Size = types.StringValue("S-1")
			planned.CmekID = types.StringUnknown()
			plan := tfsdk.Plan{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
			require.False(t, plan.Set(ctx, &planned).HasError())

			configValue := tfsdk.Plan{Schema: s, Raw: plan.Raw.Copy()}
			require.False(t, configValue.SetAttribute(ctx, path.Root("cmek_id"), tc.configCmek).HasError())
			cfg := tfsdk.Config{Schema: s, Raw: configValue.Raw}

			resp := &resource.ModifyPlanResponse{Plan: plan}
			(&clusterResource{}).ModifyPlan(ctx, resource.ModifyPlanRequest{Plan: plan, State: state, Config: cfg}, resp)
			require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics)

			var got types.String
			require.False(t, resp.Plan.GetAttribute(ctx, path.Root("cmek_id"), &got).HasError())
			require.Equal(t, tc.wantUnknown, got.IsUnknown())
			if !tc.wantUnknown {
				require.True(t, got.IsNull())
			}
		})
	}
}
