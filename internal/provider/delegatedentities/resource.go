package delegatedentities

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/config"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
)

const (
	ResourceName = "delegated_entity"
)

// delegatedEntityResource is the resource implementation.
type delegatedEntityResource struct {
	management.ClientWithResponsesInterface
}

// delegatedEntityResourceModel maps delegated entity schema data.
type delegatedEntityResourceModel struct {
	ID        types.String `tfsdk:"id"`
	ClusterID types.String `tfsdk:"cluster_id"`
	Entity    types.String `tfsdk:"entity"`
	CreatedAt types.String `tfsdk:"created_at"`
}

var (
	_ resource.ResourceWithConfigure   = &delegatedEntityResource{}
	_ resource.ResourceWithImportState = &delegatedEntityResource{}
)

// NewResource is a helper function to simplify the provider implementation.
func NewResource() resource.Resource {
	return &delegatedEntityResource{}
}

// Metadata returns the resource type name.
func (r *delegatedEntityResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = util.ResourceTypeName(req, ResourceName)
}

// Schema defines the schema for the resource.
func (r *delegatedEntityResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a single delegated entity (for example, an AWS IAM role ARN) that a cluster's cloud workload identity can assume. " +
			"Delegated entities belong to the cluster's parent workspace group (up to 20 entities per group), and this resource manages one entity at a time without affecting other entries in the group. " +
			"Note: because entities are scoped to the workspace group but addressed via `cluster_id`, deleting the referenced cluster while its workspace group survives causes Terraform to remove this resource from state even though the entity remains registered on the group. " +
			"Available on AWS dedicated clusters (not Shared Edition). This feature is currently in preview and may undergo changes in future releases.",
		Attributes: map[string]schema.Attribute{
			config.IDAttribute: schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The unique identifier of the delegated entity resource in the format `<cluster_id>/<entity>`.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"cluster_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The unique identifier of any cluster in the target workspace group. Changing this forces replacement.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					util.NewUUIDValidator(),
				},
			},
			"entity": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The customer-provided entity (for example, an AWS IAM role ARN such as `arn:aws:iam::123456789012:role/singlestore-s3-ro`) that the cluster's cloud workload identity can assume. Changing this forces replacement.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The RFC3339 timestamp when the delegated entity was registered.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

// Create registers a single delegated entity on the cluster's workspace group.
func (r *delegatedEntityResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan delegatedEntityResourceModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	rawClusterID := plan.ClusterID.ValueString()
	clusterID, perr := parseClusterID(rawClusterID)
	if perr != nil {
		resp.Diagnostics.AddAttributeError(path.Root("cluster_id"), perr.Summary, perr.Detail)

		return
	}

	entity := plan.Entity.ValueString()

	// Check whether the entity is already registered so two Terraform
	// configurations do not silently adopt and share ownership of one entry.
	existingResp, err := r.GetV2ClustersClusterIDDelegatedEntitiesWithResponse(ctx, clusterID)
	if serr := delegatedEntityAPIError(existingResp, err); serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}
	if existingResp.JSON200 != nil {
		if _, exists := findDelegatedEntity(*existingResp.JSON200, entity); exists {
			resp.Diagnostics.AddError(
				"Delegated entity already exists",
				fmt.Sprintf("Delegated entity %q is already registered on cluster %s. Import it into Terraform state instead:\n\n"+
					"  terraform import singlestoredb_delegated_entity.<name> %q", entity, rawClusterID, formatResourceID(rawClusterID, entity)),
			)

			return
		}
	}

	postResp, err := r.PostV2ClustersClusterIDDelegatedEntitiesWithResponse(ctx, clusterID, management.DelegatedEntitiesAppend{
		Entities: []string{entity},
	})
	if serr := delegatedEntityAPIError(postResp, err); serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	var confirmed management.DelegatedEntity
	var found bool
	if postResp.JSON200 != nil {
		confirmed, found = findDelegatedEntity(*postResp.JSON200, entity)
	}
	if !found {
		var werr *util.SummaryWithDetailError
		confirmed, werr = waitForDelegatedEntity(ctx, r.ClientWithResponsesInterface, clusterID, entity, config.DelegatedEntityCreationTimeout)
		if werr != nil {
			// POST already succeeded, so record the resource identity in state
			// before returning the error. Terraform will mark it tainted rather
			// than dropping it and failing on the next apply with "already exists".
			partial := delegatedEntityResourceModel{
				ID:        types.StringValue(formatResourceID(rawClusterID, entity)),
				ClusterID: plan.ClusterID,
				Entity:    plan.Entity,
				CreatedAt: types.StringNull(),
			}
			resp.Diagnostics.Append(resp.State.Set(ctx, &partial)...)
			resp.Diagnostics.AddError(werr.Summary, werr.Detail)

			return
		}
	}

	state := toDelegatedEntityModel(rawClusterID, confirmed)
	diags = resp.State.Set(ctx, &state)
	resp.Diagnostics.Append(diags...)
}

// Read refreshes the Terraform state with the latest delegated entity data.
func (r *delegatedEntityResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state delegatedEntityResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	rawClusterID := state.ClusterID.ValueString()
	clusterID, perr := parseClusterID(rawClusterID)
	if perr != nil {
		resp.Diagnostics.AddAttributeError(path.Root("cluster_id"), perr.Summary, perr.Detail)

		return
	}

	listResp, err := r.GetV2ClustersClusterIDDelegatedEntitiesWithResponse(ctx, clusterID)
	if serr := delegatedEntityAPIError(listResp, err, util.ReturnNilOnNotFound); serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	if listResp.StatusCode() == http.StatusNotFound {
		resp.State.RemoveResource(ctx)

		return
	}

	if listResp.JSON200 == nil {
		contentType := ""
		if listResp.HTTPResponse != nil {
			contentType = listResp.HTTPResponse.Header.Get("Content-Type")
		}
		resp.Diagnostics.AddError(
			"Delegated entity read returned an unreadable response",
			fmt.Sprintf("GET /v2/clusters/%s/delegatedEntities returned status code OK without a JSON list (Content-Type %q). Try again later.",
				clusterID, contentType),
		)

		return
	}

	found, ok := findDelegatedEntity(*listResp.JSON200, state.Entity.ValueString())
	if !ok {
		// Entity was removed outside Terraform; drop from state so plan recreates it.
		resp.State.RemoveResource(ctx)

		return
	}

	refreshed := toDelegatedEntityModel(rawClusterID, found)
	diags = resp.State.Set(ctx, &refreshed)
	resp.Diagnostics.Append(diags...)
}

// Update is unreachable because every configurable attribute forces replacement.
func (r *delegatedEntityResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Update is not supported for this resource.", "Update is not supported for this resource.")
}

// Delete removes the single delegated entity from the cluster's workspace group.
func (r *delegatedEntityResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state delegatedEntityResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	clusterID, perr := parseClusterID(state.ClusterID.ValueString())
	if perr != nil {
		resp.Diagnostics.AddAttributeError(path.Root("cluster_id"), perr.Summary, perr.Detail)

		return
	}

	entity := state.Entity.ValueString()
	entities := []string{entity}

	deleteResp, err := r.DeleteV2ClustersClusterIDDelegatedEntitiesWithResponse(
		ctx,
		clusterID,
		&management.DeleteV2ClustersClusterIDDelegatedEntitiesParams{},
		management.DelegatedEntitiesRemove{Entities: &entities},
	)
	if err != nil {
		serr := util.StatusOK(deleteResp, err)
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	switch deleteResp.StatusCode() {
	case http.StatusNoContent, http.StatusOK, http.StatusNotFound:
		return
	case http.StatusMultiStatus:
		if deleteResp.JSON207 == nil {
			resp.Diagnostics.AddError(
				"Failed to delete delegated entity",
				fmt.Sprintf("DELETE /v2/clusters/%s/delegatedEntities returned status 207 Multi-Status with an unreadable body: %s",
					clusterID, util.MaybeBody(deleteResp)),
			)

			return
		}
		if slices.Contains(deleteResp.JSON207.Failed, entity) {
			resp.Diagnostics.AddError(
				"Failed to delete delegated entity",
				fmt.Sprintf("Management API failed to remove delegated entity %q from cluster %s. Response body: %s",
					entity, clusterID, util.MaybeBody(deleteResp)),
			)

			return
		}

		return
	default:
		if serr := delegatedEntityAPIError(deleteResp, nil); serr != nil {
			resp.Diagnostics.AddError(serr.Summary, serr.Detail)
		}
	}
}

// ImportState imports a delegated entity using an ID of the form "<cluster_id>/<entity>".
func (r *delegatedEntityResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	_, rawClusterID, entity, perr := parseImportID(req.ID)
	if perr != nil {
		resp.Diagnostics.AddError(perr.Summary, perr.Detail)

		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(config.IDAttribute), formatResourceID(rawClusterID, entity))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("cluster_id"), rawClusterID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("entity"), entity)...)
}

// Configure adds the provider configured client to the resource.
func (r *delegatedEntityResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	r.ClientWithResponsesInterface = req.ProviderData.(management.ClientWithResponsesInterface)
}

func toDelegatedEntityModel(clusterID string, item management.DelegatedEntity) delegatedEntityResourceModel {
	return delegatedEntityResourceModel{
		ID:        types.StringValue(formatResourceID(clusterID, item.Entity)),
		ClusterID: types.StringValue(clusterID),
		Entity:    types.StringValue(item.Entity),
		CreatedAt: types.StringValue(item.CreatedAt.UTC().Format(time.RFC3339)),
	}
}
