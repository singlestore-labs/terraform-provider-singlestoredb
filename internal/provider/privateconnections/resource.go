package privateconnections

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/resourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/float32default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/config"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
)

const (
	ResourceName = "private_connection"
)

var (
	_ resource.ResourceWithConfigure        = &privateConnectionResource{}
	_ resource.ResourceWithConfigValidators = &privateConnectionResource{}
	_ resource.ResourceWithModifyPlan       = &privateConnectionResource{}
	_ resource.ResourceWithImportState      = &privateConnectionResource{}
)

// privateConnectionResource is the resource implementation.
type privateConnectionResource struct {
	management.ClientWithResponsesInterface
}

// privateConnectionModel maps the resource schema data.
type PrivateConnectionModel struct {
	ID                types.String  `tfsdk:"id"`
	ActiveAt          types.String  `tfsdk:"active_at"`
	AllowList         types.String  `tfsdk:"allow_list"`
	KaiEndpointID     types.String  `tfsdk:"kai_endpoint_id"`
	CreatedAt         types.String  `tfsdk:"created_at"`
	DeletedAt         types.String  `tfsdk:"deleted_at"`
	Endpoint          types.String  `tfsdk:"endpoint"`
	OutboundAllowList types.String  `tfsdk:"outbound_allow_list"`
	ServiceName       types.String  `tfsdk:"service_name"`
	Status            types.String  `tfsdk:"status"`
	SQLPort           types.Float32 `tfsdk:"sql_port"`
	Type              types.String  `tfsdk:"type"`
	WebsocketsPort    types.Float32 `tfsdk:"web_socket_port"`
	UpdatedAt         types.String  `tfsdk:"updated_at"`
	WorkspaceGroupID  types.String  `tfsdk:"workspace_group_id"`
	WorkspaceID       types.String  `tfsdk:"workspace_id"`
	ClusterID         types.String  `tfsdk:"cluster_id"`
}

const (
	defaultSQLPort       float32 = 3306
	defaultWebsocketPort float32 = 443
)

// NewResource is a helper function to simplify the provider implementation.
func NewResource() resource.Resource {
	return &privateConnectionResource{}
}

// Metadata returns the resource type name.
func (r *privateConnectionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = util.ResourceTypeName(req, ResourceName)
}

// Schema defines the schema for the resource.
func (r *privateConnectionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		DeprecationMessage:  config.PrivateConnectionResourceDeprecationMessage,
		MarkdownDescription: "Deprecated. Use the `singlestoredb_private_connection_v2` resource instead. This resource calls the v1 private connections API and is removed in v1.0.0, the first release on or after April 30, 2027. Manage SingleStoreDB workspace private connections with this resource.",
		Attributes: map[string]schema.Attribute{
			config.IDAttribute: schema.StringAttribute{
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Computed:            true,
				MarkdownDescription: "The unique identifier of the private connection.",
			},
			"active_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The timestamp of when the private connection became active.",
			},
			"allow_list": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "The private connection allow list. This is the account ID for AWS,  subscription ID for Azure, and the project name GCP.",
			},
			"kai_endpoint_id": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "VPC Endpoint ID for AWS.",
			},
			"created_at": schema.StringAttribute{
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Computed:            true,
				MarkdownDescription: "The timestamp of when the private connection was created.",
			},
			"deleted_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The timestamp of when the private connection was deleted.",
			},
			"updated_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The timestamp of when the private connection was updated.",
			},
			"endpoint": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The service endpoint.",
			},
			"outbound_allow_list": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The account ID which must be allowed for outbound connections.",
			},
			"service_name": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The name of the private connection service.",
			},
			"type": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The private connection type.",
				Validators: []validator.String{
					stringvalidator.OneOf(string(management.PrivateConnectionCreateV2TypeINBOUND), string(management.PrivateConnectionCreateV2TypeOUTBOUND)),
				},
				Default: stringdefault.StaticString(string(management.PrivateConnectionCreateV2TypeINBOUND)),
			},
			"status": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The status of the private connection.",
			},
			"sql_port": schema.Float32Attribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The SQL port.",
				Default:             float32default.StaticFloat32(defaultSQLPort),
			},
			"web_socket_port": schema.Float32Attribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The websockets port.",
				Default:             float32default.StaticFloat32(defaultWebsocketPort),
			},
			"workspace_group_id": schema.StringAttribute{
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators:          []validator.String{util.NewUUIDValidator()},
				DeprecationMessage:  "Use cluster_id instead. This temporary alias is removed with the workspace resources in v0.3.0, the first release on or after April 30, 2027. When set alone, the group must contain exactly one active workspace, which is used as the cluster.",
				MarkdownDescription: "Deprecated temporary alias. The ID of the workspace group; used to resolve a cluster ID when cluster_id and workspace_id are unset. Removed with the workspace resources in v0.3.0, the first release on or after April 30, 2027.",
			},
			"workspace_id": schema.StringAttribute{
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators:          []validator.String{util.NewUUIDValidator()},
				DeprecationMessage:  "Use cluster_id instead. This temporary alias for cluster_id is removed with the workspace resources in v0.3.0, the first release on or after April 30, 2027.",
				MarkdownDescription: "Deprecated temporary alias for cluster_id (the cluster to connect with). Removed with the workspace resources in v0.3.0, the first release on or after April 30, 2027.",
			},
			"cluster_id": schema.StringAttribute{
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				MarkdownDescription: "The ID of the cluster to connect with.",
				Validators:          []validator.String{util.NewUUIDValidator()},
			},
		},
	}
}

// Create creates the resource and sets the initial Terraform state.
func (r *privateConnectionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan PrivateConnectionModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	verr := ValidatePrivateConnection(plan, false)
	if verr != nil {
		resp.Diagnostics.AddError(
			verr.Summary,
			verr.Detail,
		)

		return
	}

	privateConnectionType, err := util.PrivateConnectionTypeString(plan.Type)
	if err != nil {
		resp.Diagnostics.AddError(
			err.Error(),
			err.Error(),
		)

		return
	}

	clusterID, rerr := resolveClusterID(ctx, r.ClientWithResponsesInterface, plan)
	if rerr != nil {
		resp.Diagnostics.AddError(rerr.Summary, rerr.Detail)

		return
	}

	// If custom socket are not enabled, sqlPort and websocketPort must be empty
	var sqlPort *float32
	if plan.SQLPort.ValueFloat32() != defaultSQLPort {
		sqlPort = util.MaybeFloat32(plan.SQLPort)
	}

	var websocketPort *float32
	if plan.WebsocketsPort.ValueFloat32() != defaultWebsocketPort {
		websocketPort = util.MaybeFloat32(plan.WebsocketsPort)
	}

	privateConnectionCreateResponse, err := r.PostV2PrivateConnectionsWithResponse(ctx, management.PostV2PrivateConnectionsJSONRequestBody{
		AllowList:      util.MaybeString(plan.AllowList),
		KaiEndpointID:  util.MaybeString(plan.KaiEndpointID),
		ServiceName:    util.MaybeString(plan.ServiceName),
		SqlPort:        sqlPort,
		Type:           &privateConnectionType,
		WebsocketsPort: websocketPort,
		ClusterID:      clusterID,
	})

	if serr := createResponseError(privateConnectionCreateResponse, err, clusterID); serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	id := privateConnectionCreateResponse.JSON200.PrivateConnectionID
	// Record the connection before waiting. Terraform keeps a resource only when
	// Create stores it, so a wait failure taints this connection instead of
	// leaving it untracked for the next apply to duplicate.
	created := plan
	created.ID = util.UUIDStringValue(id)
	clearUnknown(&created)
	resp.Diagnostics.Append(resp.State.Set(ctx, &created)...)
	if resp.Diagnostics.HasError() {
		resp.Diagnostics.AddError(
			"Private connection created but not stored in state",
			fmt.Sprintf("Private connection %s was created and is not tracked. Import it with terraform import, or delete it in the SingleStore Portal, before applying again.", id),
		)

		return
	}

	con, werr := WaitPrivateConnectionStatus(ctx, r.ClientWithResponsesInterface, id, waitConditionStatus(management.ClusterPrivateConnectionStatusACTIVE))
	if werr != nil {
		resp.Diagnostics.AddError(
			werr.Summary,
			werr.Detail,
		)

		return
	}

	result := toPrivateConnectionModel(con)
	preserveClusterAliases(&result, plan)

	diags = resp.State.Set(ctx, &result)
	resp.Diagnostics.Append(diags...)
}

// Read refreshes the Terraform state with the latest data.
func (r *privateConnectionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state PrivateConnectionModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	privateConnection, err := r.GetV2PrivateConnectionsConnectionIDWithResponse(ctx,
		uuid.MustParse(state.ID.ValueString()),
		&management.GetV2PrivateConnectionsConnectionIDParams{},
	)
	if serr := util.StatusOK(privateConnection, err); serr != nil {
		resp.Diagnostics.AddError(
			serr.Summary,
			serr.Detail,
		)

		return
	}

	if privateConnection.JSON200.Status != nil && *privateConnection.JSON200.Status == management.ClusterPrivateConnectionStatusDELETED {
		resp.State.RemoveResource(ctx)

		return // The resource got deleted externally, deleting it from the state file to recreate.
	}

	updated := toPrivateConnectionModel(*privateConnection.JSON200)
	preserveClusterAliases(&updated, state)
	restoreWorkspaceGroupID(ctx, r.ClientWithResponsesInterface, &updated)

	diags = resp.State.Set(ctx, &updated)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Update updates the resource and sets the updated Terraform state on success.
func (r *privateConnectionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state PrivateConnectionModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	var plan PrivateConnectionModel
	diags = req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// ModifyPlan rejects every other argument change, so without an allow_list change
	// only the letter case of a cluster identifier can differ. Store the configured spelling;
	// there is nothing to send, and OUTBOUND connections reject updates.
	if plan.AllowList.Equal(state.AllowList) {
		unchanged := state
		preserveClusterAliases(&unchanged, plan)
		resp.Diagnostics.Append(resp.State.Set(ctx, &unchanged)...)

		return
	}

	verr := ValidatePrivateConnection(plan, true)
	if verr != nil {
		resp.Diagnostics.AddError(
			verr.Summary,
			verr.Detail,
		)

		return
	}

	id := uuid.MustParse(plan.ID.ValueString())

	privateConnectionUpdateResponse, err := r.PatchV2PrivateConnectionsConnectionIDWithResponse(ctx, id,
		management.PrivateConnectionUpdateV2{
			AllowList: util.MaybeString(plan.AllowList),
		},
	)
	if serr := util.StatusOK(privateConnectionUpdateResponse, err); serr != nil {
		resp.Diagnostics.AddError(
			serr.Summary,
			serr.Detail,
		)

		return
	}

	privateConnection, werr := WaitPrivateConnectionStatus(ctx, r.ClientWithResponsesInterface, id, waitConditionAllowList(util.ToString(plan.AllowList)))
	if werr != nil {
		resp.Diagnostics.AddError(
			werr.Summary,
			werr.Detail,
		)

		return
	}

	result := toPrivateConnectionModel(privateConnection)
	preserveClusterAliases(&result, plan)

	diags = resp.State.Set(ctx, &result)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *privateConnectionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state PrivateConnectionModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	privateConnectionDeleteResponse, err := r.DeleteV2PrivateConnectionsConnectionIDWithResponse(ctx,
		uuid.MustParse(state.ID.ValueString()),
	)
	if serr := util.StatusOK(privateConnectionDeleteResponse, err); serr != nil {
		resp.Diagnostics.AddError(
			serr.Summary,
			serr.Detail,
		)

		return
	}
}

// Configure adds the provider configured client to the resource.
func (r *privateConnectionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return // Should not return an error for unknown reasons.
	}

	r.ClientWithResponsesInterface = req.ProviderData.(management.ClientWithResponsesInterface)
}

// ModifyPlan emits an error if a required yet immutable field changes or if incompatible state is set.
func (r *privateConnectionResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}

	var plan PrivateConnectionModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	var state *PrivateConnectionModel
	diags = req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Check the specific "changing X is not supported" rules before the generic
	// cluster_id/workspace_id conflict check below. workspace_id and workspace_group_id
	// are Optional+Computed with UseStateForUnknown, so when a config changes only
	// cluster_id and leaves the deprecated aliases unset, the plan still carries their
	// stale prior-state values. Checking the generic conflict first would then report
	// "cluster_id and workspace_id must be equal" instead of the intended
	// "Changing cluster_id is not supported".
	if state != nil {
		if verr := ValidatePrivateConnectionModifyPlan(plan, *state); verr != nil {
			resp.Diagnostics.AddError(verr.Summary, verr.Detail)

			return
		}
	}

	if conflict := conflictingClusterIdentifiers(plan); conflict != nil {
		resp.Diagnostics.AddError(conflict.Summary, conflict.Detail)

		return
	}
}

// ImportState results in Terraform managing the resource that was not previously managed.
func (r *privateConnectionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	util.ImportStatePassthroughID(ctx, req, resp)
}

// ConfigValidators requires at least one cluster identifier at plan time. Without this,
// a config with none of cluster_id/workspace_id/workspace_group_id set passes plan and
// only fails later, mid-apply, inside resolveClusterID.
func (r *privateConnectionResource) ConfigValidators(_ context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{
		resourcevalidator.AtLeastOneOf(
			path.MatchRoot("cluster_id"),
			path.MatchRoot("workspace_id"),
			path.MatchRoot("workspace_group_id"),
		),
	}
}

// preserveClusterAliases keeps the cluster identifiers from the plan or prior state where
// the v2 API does not return them; it never returns a workspace group ID. It also keeps
// the prior spelling when the API returns the same UUID in lowercase, because Terraform
// requires a configured value to come back unchanged. Values that are still unknown
// become null because Terraform rejects unknown values after apply.
func preserveClusterAliases(result *PrivateConnectionModel, prior PrivateConnectionModel) {
	result.WorkspaceGroupID = knownOrNull(prior.WorkspaceGroupID)
	result.WorkspaceID = keepPriorUUIDSpelling(result.WorkspaceID, prior.WorkspaceID)
	result.ClusterID = keepPriorUUIDSpelling(result.ClusterID, prior.ClusterID)
}

func keepPriorUUIDSpelling(got, prior types.String) types.String {
	if got.IsNull() || got.IsUnknown() || util.SameUUID(got, prior) {
		return knownOrNull(prior)
	}

	return got
}

// createResponseError reports a create that failed or returned no ID. Only a failure
// that may have landed gets the import guidance.
func createResponseError(created *management.PostV2PrivateConnectionsResponse, err error, clusterID uuid.UUID) *util.SummaryWithDetailError {
	if serr := util.StatusOK(created, err); serr != nil {
		if util.MayHaveBeenApplied(created, err) {
			return unknownCreateOutcome(serr, clusterID)
		}

		return serr
	}
	if created.JSON200 == nil {
		return unknownCreateOutcome(&util.SummaryWithDetailError{
			Summary: "Private connection create returned an unreadable response",
			Detail:  "POST /v2/privateConnections returned status code OK without a JSON body.",
		}, clusterID)
	}

	return nil
}

// unknownCreateOutcome explains a create that may have landed. The HTTP client retries a
// POST after a network error, 429, or 5xx, and a retry of a request that landed can be
// rejected as a conflict, so a connection may exist that Terraform does not track.
func unknownCreateOutcome(serr *util.SummaryWithDetailError, clusterID uuid.UUID) *util.SummaryWithDetailError {
	return &util.SummaryWithDetailError{
		Summary: "Private connection may have been created",
		Detail: fmt.Sprintf("%s\n\nA private connection for cluster %s may have been created before this error. "+
			"Before applying again, check the cluster's private connections in the SingleStore Portal or with the singlestoredb_private_connections data source. "+
			"Import a connection that was created with `terraform import singlestoredb_private_connection.<name> <id>`, or delete it; "+
			"otherwise the next apply may create a second connection.", serr.Detail, clusterID),
	}
}

// clearUnknown nulls values that are still unknown so the plan can be stored right
// after create. The next refresh fills them from the API.
func clearUnknown(model *PrivateConnectionModel) {
	for _, value := range []*types.String{
		&model.ActiveAt, &model.AllowList, &model.KaiEndpointID, &model.CreatedAt, &model.DeletedAt,
		&model.Endpoint, &model.OutboundAllowList, &model.ServiceName, &model.Status, &model.Type,
		&model.UpdatedAt, &model.WorkspaceGroupID, &model.WorkspaceID, &model.ClusterID,
	} {
		*value = knownOrNull(*value)
	}
	if model.SQLPort.IsUnknown() {
		model.SQLPort = types.Float32Null()
	}
	if model.WebsocketsPort.IsUnknown() {
		model.WebsocketsPort = types.Float32Null()
	}
}

func knownOrNull(value types.String) types.String {
	if value.IsUnknown() {
		return types.StringNull()
	}

	return value
}

func toPrivateConnectionModel(privateConnection management.ClusterPrivateConnection) PrivateConnectionModel {
	var kaiEndpointID types.String
	if privateConnection.AllowedPrivateLinkIDs != nil && len(*privateConnection.AllowedPrivateLinkIDs) > 0 {
		kaiEndpointID = types.StringValue((*privateConnection.AllowedPrivateLinkIDs)[0])
	}
	model := PrivateConnectionModel{
		ID:                util.UUIDStringValue(privateConnection.PrivateConnectionID),
		ActiveAt:          util.MaybeStringValue(privateConnection.ActiveAt),
		AllowList:         util.MaybeStringValue(privateConnection.AllowList),
		CreatedAt:         util.MaybeStringValue(privateConnection.CreatedAt),
		DeletedAt:         util.MaybeStringValue(privateConnection.DeletedAt),
		Status:            util.StringValueOrNull(privateConnection.Status),
		OutboundAllowList: util.MaybeStringValue(privateConnection.OutboundAllowList),
		ServiceName:       util.MaybeStringValue(privateConnection.ServiceName),
		Endpoint:          util.MaybeStringValue(privateConnection.Endpoint),
		KaiEndpointID:     kaiEndpointID,
		Type:              util.StringValueOrNull(privateConnection.Type),
		UpdatedAt:         util.MaybeStringValue(privateConnection.UpdatedAt),
		ClusterID:         util.MaybeUUIDStringValue(privateConnection.ClusterID),
		WorkspaceID:       util.MaybeUUIDStringValue(privateConnection.ClusterID), // deprecated alias
		WorkspaceGroupID:  types.StringNull(),
		SQLPort:           types.Float32PointerValue(privateConnection.SqlPort),
		WebsocketsPort:    types.Float32PointerValue(privateConnection.WebsocketsPort),
	}
	if model.SQLPort.IsNull() || model.SQLPort.IsUnknown() {
		model.SQLPort = types.Float32Value(defaultSQLPort)
	}
	if model.WebsocketsPort.IsNull() || model.WebsocketsPort.IsUnknown() {
		model.WebsocketsPort = types.Float32Value(defaultWebsocketPort)
	}

	return model
}
