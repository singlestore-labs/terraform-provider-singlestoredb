package mtlscabundles

import (
	"context"
	"fmt"
	"net/http"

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

	// The bundle may have been unknown at plan, so the validator skipped it.
	bundle := plan.CABundle.ValueString()
	if err := validateBundle(bundle); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("ca_bundle"), "Invalid CA bundle", err.Error())

		return
	}

	plan.ID = types.StringValue(id.String())
	landed, mayHaveLanded, serr := r.upload(ctx, id, bundle)
	if serr != nil {
		// Without state, an upload that landed is left in place even after
		// the resource is removed from config, so save it as tainted.
		if mayHaveLanded {
			resp.Diagnostics.Append(resp.Private.SetKey(ctx, unconfirmedKey, []byte("true"))...)
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
			serr.Detail += "\n\n" + savedAsTainted
		}
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	if !landed {
		_, werr := poll(ctx, uploadTimeout, r.observer(id), uploaded(bundle))
		if werr != nil {
			// The upload may still land.
			resp.Diagnostics.Append(resp.Private.SetKey(ctx, unconfirmedKey, []byte("true"))...)
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
			resp.Diagnostics.AddError(fmt.Sprintf("Failed to wait for the mTLS CA bundle of cluster %s", id), werr.Error()+". "+savedAsTainted)

			return
		}
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// upload sends POST. The first result reports whether the bundle is already
// in place: the shared HTTP client retries a POST after 5xx, 429, or a network
// error, so a retry gets 409 once an earlier attempt has landed. On error, the
// second reports whether an attempt may have been accepted anyway: the client
// gives up after its retries without knowing whether any of them landed.
func (r *mtlsCABundleResource) upload(ctx context.Context, id management.ClusterID, bundle string) (bool, bool, *util.SummaryWithDetailError) {
	postResp, err := r.PostV2ClustersClusterIDCaBundleWithResponse(ctx, id, management.CABundleUpload{CaBundle: bundle})
	if err == nil && postResp.StatusCode() == http.StatusConflict {
		current, serr := r.read(ctx, id)
		if serr != nil {
			// The 409 may have come from a retry after this upload landed.
			// Read drops the resource if a different bundle is in place.
			return false, true, serr
		}

		// A POST during an upload is accepted, so a 409 with nothing in place
		// means a removal ran between POST and GET; importing would find
		// nothing.
		if current.absent() {
			return false, false, conflictWithoutBundleError(id)
		}

		if !sameBundle(current.bundle.CaBundle, bundle) {
			return false, false, existingBundleError(id)
		}

		// PENDING is reserved in the API; if it is returned, wait for UPLOADED.
		return current.bundle.State != management.CABundleStatePENDING, false, nil
	}

	if serr := util.StatusOK(postResp, err, notFoundIsMissingCluster(id)); serr != nil {
		return false, !rejected(postResp, err), serr
	}

	return false, false, nil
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

	current, serr := r.read(ctx, id)
	if serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	// Removed outside Terraform, a failed upload, or the cluster is gone.
	if current.absent() {
		resp.State.RemoveResource(ctx)

		return
	}

	unconfirmed, diags := req.Private.GetKey(ctx, unconfirmedKey)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	if unconfirmed != nil {
		// Copying a different bundle into state would let Delete remove a
		// bundle this resource never uploaded, such as one a 409 found.
		// Without the resource, the next apply's upload gets 409 and reports
		// the existing bundle.
		if !sameBundle(current.bundle.CaBundle, state.CABundle.ValueString()) {
			resp.State.RemoveResource(ctx)

			return
		}

		resp.Diagnostics.Append(resp.Private.SetKey(ctx, unconfirmedKey, nil)...)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, refreshedModel(id, state, current.bundle.CaBundle))...)
}

// refreshedModel copies the API bundle into state. It keeps the stored
// ca_bundle when the API's holds the same certificates, and the stored
// cluster_id when it spells the same UUID. keepEquivalentState already
// prevents a replacement; keeping the values here also keeps -refresh-only
// from reporting them as changed outside Terraform. Import has no stored
// values.
func refreshedModel(id management.ClusterID, prior mtlsCABundleResourceModel, bundle string) mtlsCABundleResourceModel {
	caBundle := types.StringValue(bundle)
	if sameCertificates(prior.CABundle.ValueString(), bundle) {
		caBundle = prior.CABundle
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

	current, serr := r.read(ctx, id)
	if serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	if current.absent() {
		return
	}

	// DELETE removes whatever bundle the group has, so leave a bundle that
	// someone else uploaded alone.
	if !sameBundle(current.bundle.CaBundle, state.CABundle.ValueString()) {
		resp.Diagnostics.AddWarning("A different mTLS CA bundle is in place",
			fmt.Sprintf("The workspace group of cluster %s has a different CA bundle from the one this resource uploaded, so Terraform left it in place "+
				"and removed the resource from state. To manage that bundle, import it: terraform import ADDRESS %s", id, id))

		return
	}

	delResp, err := r.DeleteV2ClustersClusterIDCaBundleWithResponse(ctx, id)
	if serr := util.StatusOK(delResp, err, util.ReturnNilOnNotFound, noContentIsOK); serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	if _, werr := poll(ctx, removalTimeout, r.observer(id), removed); werr != nil {
		resp.Diagnostics.AddError(fmt.Sprintf("Failed to wait for the removal of the mTLS CA bundle of cluster %s", id), werr.Error())
	}
}

// read sends one GET and returns 404 or a readable 200; anything else is an
// error.
func (r *mtlsCABundleResource) read(ctx context.Context, id management.ClusterID) (observation, *util.SummaryWithDetailError) {
	getResp, err := r.GetV2ClustersClusterIDCaBundleWithResponse(ctx, id)
	if serr := util.StatusOK(getResp, err, util.ReturnNilOnNotFound); serr != nil {
		return observation{}, serr
	}

	o := observation{status: getResp.StatusCode(), bundle: getResp.JSON200}
	if o.status == http.StatusOK && o.bundle == nil {
		return o, unreadableResponse(id, getResp.HTTPResponse)
	}

	return o, nil
}

func (r *mtlsCABundleResource) observer(id management.ClusterID) func(context.Context) observation {
	return func(ctx context.Context) observation {
		return observe(ctx, r.ClientWithResponsesInterface, id)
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

// unconfirmedKey marks, in private state, a resource saved after an upload
// that may not have landed, until Read finds its bundle in place.
const unconfirmedKey = "unconfirmed_upload"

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
