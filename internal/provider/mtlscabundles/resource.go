package mtlscabundles

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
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

const ResourceName = "mtls_ca_bundle"

var (
	_ resource.ResourceWithConfigure   = &mtlsCABundleResource{}
	_ resource.ResourceWithImportState = &mtlsCABundleResource{}
)

type mtlsCABundleResource struct {
	management.ClientWithResponsesInterface
}

type mtlsCABundleResourceModel struct {
	ID        types.String `tfsdk:"id"`
	ClusterID types.String `tfsdk:"cluster_id"`
	CABundle  types.String `tfsdk:"ca_bundle"`
}

func NewResource() resource.Resource {
	return &mtlsCABundleResource{}
}

func (r *mtlsCABundleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = util.ResourceTypeName(req, ResourceName)
}

func (r *mtlsCABundleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manage the CA bundle that a SingleStoreDB cluster uses to verify client certificates for mutual TLS (mTLS) connections. " +
			"Clusters in a workspace group share one CA bundle. Declare this resource only once for the group, in one Terraform state, using any member cluster's ID. The provider does not enforce exclusive ownership. " +
			"Changing any argument removes the bundle and uploads the new one, so mTLS connections that need it fail in between. " +
			"This is not the SingleStore server CA bundle that clients use to verify the server.",
		Attributes: map[string]schema.Attribute{
			config.IDAttribute: schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The resource ID. The CA bundle has no ID of its own, so this is `cluster_id` in canonical UUID form. Use it to import the resource.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"cluster_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The ID of a cluster in the workspace group. The bundle applies to every cluster in that group.",
				PlanModifiers: []planmodifier.String{
					keepSameUUID(),
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{util.NewUUIDValidator()},
			},
			"ca_bundle": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "The PEM-encoded CA certificates used to verify client certificates for mTLS connections. " +
					"It must start with `-----BEGIN CERTIFICATE-----` and contain only certificates. " +
					"Changes to line endings, whitespace, or comments are not changes. " +
					"To load it from a file, use `file(\"${path.module}/ca.pem\")`.",
				PlanModifiers: []planmodifier.String{
					keepSameCertificates(),
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{bundleValidator{}},
			},
		},
	}
}

func (r *mtlsCABundleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	r.ClientWithResponsesInterface = req.ProviderData.(management.ClientWithResponsesInterface)
}

func (r *mtlsCABundleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan mtlsCABundleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id, perr := parseClusterID(plan.ClusterID.ValueString())
	if perr != nil {
		resp.Diagnostics.AddAttributeError(path.Root("cluster_id"), perr.Summary, perr.Detail)

		return
	}

	// A bundle unknown at plan skips the validator then. Terraform runs it
	// again at apply once the bundle is known, but an invalid bundle must
	// never be sent, so check here too.
	bundle := plan.CABundle.ValueString()
	if err := validateBundle(bundle); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("ca_bundle"), "Invalid CA bundle", err.Error())

		return
	}

	plan.ID = types.StringValue(id.String())
	mayHaveLanded, serr := r.upload(ctx, id, bundle)
	uploadDeadline := time.Now().Add(uploadTimeout)
	if serr == nil {
		if werr := poll(ctx, uploadTimeout, r.observer(id), uploaded(bundle)); werr != nil {
			// The upload may still land.
			mayHaveLanded = true
			serr = &util.SummaryWithDetailError{
				Summary: fmt.Sprintf("Failed to wait for the mTLS CA bundle of cluster %s", id),
				Detail:  werr.Error() + ".",
			}
		}
	}

	if serr != nil {
		// Without state, an upload that landed is left in place even after
		// the resource is removed from config, so save it as tainted.
		if mayHaveLanded {
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
			resp.Diagnostics.Append(setPendingUpload(ctx, resp.Private, uploadDeadline)...)
			serr.Detail += "\n\n" + savedAsTainted
		}
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// upload sends POST. On error, it reports whether an attempt may have been
// accepted anyway: the shared HTTP client retries a POST after 5xx, 429, or a
// network error, and gives up without knowing whether any attempt landed. For
// the same reason, a 409 whose GET shows this bundle is a retry after an
// earlier attempt landed; Create's wait then confirms it is UPLOADED.
func (r *mtlsCABundleResource) upload(ctx context.Context, id management.ClusterID, bundle string) (bool, *util.SummaryWithDetailError) {
	postResp, err := r.PostV2ClustersClusterIDCaBundleWithResponse(ctx, id, management.CABundleUpload{CaBundle: bundle})
	if err == nil && postResp.StatusCode() == http.StatusConflict {
		current, serr := r.read(ctx, id)
		if serr != nil {
			// The 409 may have come from a retry after this upload landed.
			// Read drops the resource if a different bundle is in place.
			return true, serr
		}

		// A POST during an upload is accepted, so a 409 with nothing in place
		// means a removal ran between POST and GET; importing would find
		// nothing.
		if current.absent() {
			return false, conflictWithoutBundleError(id)
		}

		if !current.holds(bundle) {
			return false, existingBundleError(id)
		}

		return false, nil
	}

	if serr := util.StatusOK(postResp, err, notFoundIsMissingCluster(id)); serr != nil {
		return !rejected(postResp, err), serr
	}

	return false, nil
}

// rejected reports a 4xx other than 429: the API refused the upload, so no
// attempt landed. Once the client gives up retrying, it returns an error
// instead of a response.
func rejected(resp *management.PostV2ClustersClusterIDCaBundleResponse, err error) bool {
	if err != nil {
		return false
	}

	code := resp.StatusCode()

	return code >= http.StatusBadRequest && code < http.StatusInternalServerError && code != http.StatusTooManyRequests
}

func (r *mtlsCABundleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state mtlsCABundleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id, perr := parseClusterID(state.ID.ValueString())
	if perr != nil {
		resp.Diagnostics.AddAttributeError(path.Root(config.IDAttribute), perr.Summary, perr.Detail)

		return
	}

	current, deadline, diags := r.readWithPending(ctx, req.Private, id)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// An unconfirmed upload may still be in flight, which GET cannot tell
	// apart from nothing uploaded. Keep the resource so destroy or the
	// replacement can remove the bundle if it lands.
	if current.absent() && inGrace(deadline) {
		return
	}

	// Removed outside Terraform, a failed upload, or the cluster is gone.
	if current.absent() {
		resp.State.RemoveResource(ctx)

		return
	}

	// A different bundle is dropped rather than copied into state, so Delete
	// never removes a bundle this resource did not upload. The plan then shows
	// a plain create, so warn about what that apply will do. Import has no
	// stored bundle and adopts the one in place.
	if !state.CABundle.IsNull() && !current.holds(state.CABundle.ValueString()) {
		resp.Diagnostics.AddWarning(differentBundleSummary,
			fmt.Sprintf("The workspace group of cluster %s has a CA bundle that this resource did not upload, so Terraform removed the resource from state "+
				"and left that bundle in place. The next apply adopts it if ca_bundle holds the same certificates, and fails otherwise. "+
				"To replace it with ca_bundle, import it first: terraform import ADDRESS %s", id, id))
		resp.State.RemoveResource(ctx)

		return
	}

	if !deadline.IsZero() {
		resp.Diagnostics.Append(clearPendingUpload(ctx, resp.Private)...)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, refreshedModel(id, state, current.bundle.CaBundle))...)
}

// refreshedModel keeps the stored ca_bundle, which Read has checked holds the
// API's certificates, and the stored cluster_id when it spells the same UUID.
// keepEquivalentState already prevents a replacement; keeping the values here
// also keeps -refresh-only from reporting them as changed outside Terraform.
// Import has no stored values.
func refreshedModel(id management.ClusterID, prior mtlsCABundleResourceModel, bundle string) mtlsCABundleResourceModel {
	caBundle := prior.CABundle
	if caBundle.IsNull() {
		caBundle = types.StringValue(bundle)
	}

	clusterID := types.StringValue(id.String())
	if sameUUID(prior.ClusterID.ValueString(), id.String()) {
		clusterID = prior.ClusterID
	}

	return mtlsCABundleResourceModel{
		ID:        types.StringValue(id.String()),
		ClusterID: clusterID,
		CABundle:  caBundle,
	}
}

// Update is never called with a change: every argument requires replacement.
func (r *mtlsCABundleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state mtlsCABundleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *mtlsCABundleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state mtlsCABundleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id, perr := parseClusterID(state.ID.ValueString())
	if perr != nil {
		resp.Diagnostics.AddAttributeError(path.Root(config.IDAttribute), perr.Summary, perr.Detail)

		return
	}

	current, deadline, diags := r.readWithPending(ctx, req.Private, id)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Read keeps a resource whose upload may still land, and with
	// -refresh=false Read does not run at all, so wait here before
	// accepting that nothing landed.
	current, diags = r.settlePendingUpload(ctx, id, current, deadline)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	if current.absent() {
		return
	}

	// DELETE removes whatever bundle the group has, so leave a bundle that
	// someone else uploaded alone.
	if !current.holds(state.CABundle.ValueString()) {
		resp.Diagnostics.AddWarning(differentBundleSummary,
			fmt.Sprintf("The workspace group of cluster %s has a different CA bundle from the one this resource uploaded, so Terraform left it in place "+
				"and removed the resource from state. To manage that bundle, import it: terraform import ADDRESS %s", id, id))

		return
	}

	delResp, err := r.DeleteV2ClustersClusterIDCaBundleWithResponse(ctx, id)
	if serr := util.StatusOK(delResp, err, util.ReturnNilOnNotFound, noContentIsOK); serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	if werr := poll(ctx, removalTimeout, r.observer(id), removed); werr != nil {
		resp.Diagnostics.AddError(fmt.Sprintf("Failed to wait for the removal of the mTLS CA bundle of cluster %s", id), werr.Error())
	}
}

// read sends one GET. Anything but 404 or a readable 200 is an error, and the
// observation is filled in either way for the waits.
func (r *mtlsCABundleResource) read(ctx context.Context, id management.ClusterID) (observation, *util.SummaryWithDetailError) {
	getResp, err := r.GetV2ClustersClusterIDCaBundleWithResponse(ctx, id)
	if err != nil {
		return observation{err: err}, util.StatusOK(getResp, err)
	}

	o := observation{status: getResp.StatusCode(), bundle: getResp.JSON200}
	if serr := util.StatusOK(getResp, nil, util.ReturnNilOnNotFound); serr != nil {
		return o, serr
	}

	if o.status == http.StatusOK && o.bundle == nil {
		return o, unreadableResponse(id, getResp.HTTPResponse)
	}

	return o, nil
}

func (r *mtlsCABundleResource) observer(id management.ClusterID) func(context.Context) observation {
	return func(ctx context.Context) observation {
		o, _ := r.read(ctx, id)

		return o
	}
}

func (r *mtlsCABundleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	util.ImportStatePassthroughID(ctx, req, resp)
}

func parseClusterID(value string) (uuid.UUID, *util.SummaryWithDetailError) {
	id, err := uuid.Parse(value)
	if err != nil {
		return uuid.Nil, &util.SummaryWithDetailError{
			Summary: "Invalid cluster ID",
			Detail:  fmt.Sprintf("The cluster ID %q is not a valid UUID: %s.", value, err),
		}
	}

	return id, nil
}

func noContentIsOK(code int) (bool, *util.SummaryWithDetailError) {
	return code == http.StatusNoContent, nil
}

func existingBundleError(id management.ClusterID) *util.SummaryWithDetailError {
	return &util.SummaryWithDetailError{
		Summary: "The workspace group already has an mTLS CA bundle",
		Detail: fmt.Sprintf("The workspace group of cluster %s already has a CA bundle. "+
			"Clusters in a workspace group share one CA bundle, so it may be managed by a singlestoredb_mtls_ca_bundle for another cluster in the group. "+
			"To manage it with this resource, import it: terraform import ADDRESS %s", id, id),
	}
}

func conflictWithoutBundleError(id management.ClusterID) *util.SummaryWithDetailError {
	return &util.SummaryWithDetailError{
		Summary: "The mTLS CA bundle changed during the upload",
		Detail: fmt.Sprintf("The upload for cluster %s returned 409 Conflict, but the workspace group now has no CA bundle, "+
			"so another upload or removal may have run at the same time. Run terraform apply again.", id),
	}
}

const differentBundleSummary = "A different mTLS CA bundle is in place"

const savedAsTainted = "The resource is saved as tainted; the next apply removes the bundle if it is in place and uploads it again."

func notFoundIsMissingCluster(id management.ClusterID) util.StatusOKOption {
	return func(code int) (bool, *util.SummaryWithDetailError) {
		if code == http.StatusNotFound {
			return true, &util.SummaryWithDetailError{
				Summary: "Cluster not found",
				Detail:  fmt.Sprintf("Cluster %s was not found or is terminated.", id),
			}
		}

		return false, nil
	}
}

func unreadableResponse(id management.ClusterID, httpResp *http.Response) *util.SummaryWithDetailError {
	contentType := ""
	if httpResp != nil {
		contentType = httpResp.Header.Get("Content-Type")
	}

	return &util.SummaryWithDetailError{
		Summary: "mTLS CA bundle read returned an unreadable response",
		Detail: fmt.Sprintf("GET /v2/clusters/%s/caBundle returned status code OK without a JSON CA bundle (Content-Type %q). Try again later.",
			id, contentType),
	}
}
