package mtlscabundles

import (
	"context"
	"errors"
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

// statePending is stored when Create cannot confirm the upload. The API does
// not return PENDING yet, so it marks an upload that may still land.
const statePending = string(management.CABundleStatePENDING)

var (
	_ resource.ResourceWithConfigure   = &mtlsCABundleResource{}
	_ resource.ResourceWithImportState = &mtlsCABundleResource{}
	_ resource.ResourceWithModifyPlan  = &mtlsCABundleResource{}
)

type mtlsCABundleResource struct {
	management.ClientWithResponsesInterface
}

type mtlsCABundleResourceModel struct {
	ID        types.String `tfsdk:"id"`
	ClusterID types.String `tfsdk:"cluster_id"`
	CABundle  types.String `tfsdk:"ca_bundle"`
	State     types.String `tfsdk:"state"`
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
			"Clusters in the same workspace group share one CA bundle, so manage it with one resource per workspace group. " +
			"Changing any argument removes the bundle and uploads the new one, so mTLS connections that need it fail in between. " +
			"This is not the SingleStore server CA bundle that clients use to verify the server.",
		Attributes: map[string]schema.Attribute{
			config.IDAttribute: schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The ID of the cluster: `cluster_id` in canonical UUID form.",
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
			"state": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "The state of the CA bundle: `UPLOADED` when it is in place, or `ERROR` when its removal failed and it is still in place. " +
					"`PENDING` means Terraform could not confirm the upload; the resource is then replaced on the next apply.",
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

	hadError, serr := r.checkNoBundle(ctx, id)
	if serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	var uncertain error
	if err := r.submitUpload(ctx, id, bundle); err != nil {
		var rejected *util.SummaryWithDetailError
		if errors.As(err, &rejected) {
			resp.Diagnostics.AddError(rejected.Summary, rejected.Detail)

			return
		}
		uncertain = err
	}

	tracker := &uploadTracker{
		id:        id,
		want:      bundle,
		threshold: config.MTLSCABundleConsistencyThreshold,
		hadError:  hadError,
		posted:    time.Now(),
		uncertain: uncertain,
	}
	obs := newObserver(r.ClientWithResponsesInterface, id)
	if _, werr := poll(ctx, config.MTLSCABundleUploadTimeout, obs.observe, tracker.decide, nil, time.Now); werr != nil {
		summary := fmt.Sprintf("Failed to wait for the mTLS CA bundle of cluster %s", id)
		var final finalUploadError
		if errors.As(werr, &final) {
			resp.Diagnostics.AddError(summary, werr.Error())

			return
		}

		// The upload may still land. Record the resource so Terraform taints it
		// and the next apply removes it before uploading again; leaving it out
		// of state would make the next create fail with 409.
		plan.ID = types.StringValue(id.String())
		plan.State = types.StringValue(statePending)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		resp.Diagnostics.AddError(summary, werr.Error()+
			". Terraform recorded the bundle as PENDING; the next apply removes it and uploads it again.")

		return
	}

	plan.ID = types.StringValue(id.String())
	plan.State = types.StringValue(string(management.CABundleStateUPLOADED))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// submitUpload sends POST. It returns nil when the API accepted the upload,
// and a *util.SummaryWithDetailError when it rejected it, so nothing was
// uploaded. Any other error means the upload may have been accepted although
// POST did not confirm it: the shared HTTP client retries a POST after 5xx,
// 429, or a network error, so an accepted upload can end in an error or, once
// it lands, in 409. The upload wait then decides, and Create records the
// resource as PENDING if it cannot.
func (r *mtlsCABundleResource) submitUpload(ctx context.Context, id management.ClusterID, bundle string) error {
	postResp, err := r.PostV2ClustersClusterIDCaBundleWithResponse(ctx, id, management.CABundleUpload{CaBundle: bundle})
	if err != nil {
		return err
	}

	switch postResp.StatusCode() {
	case http.StatusOK:
		return nil
	case http.StatusConflict:
		// An earlier attempt of this POST may have landed. A different bundle
		// in place means someone else's; anything else is left to the wait.
		getResp, gerr := r.GetV2ClustersClusterIDCaBundleWithResponse(ctx, id)
		if gerr == nil && inPlace(getResp.JSON200) && !bundleMatches(getResp.JSON200.CaBundle, bundle) {
			return existingBundleError(id)
		}

		return errors.New("POST returned 409 Conflict")
	default:
		if serr := util.StatusOK(postResp, nil, notFoundIsMissingCluster(id)); serr != nil {
			return serr
		}

		return nil
	}
}

// checkNoBundle fails if the workspace group already has a bundle in place,
// so the error can suggest import. POST returns 409 too, but only once an
// earlier upload has landed. It reports whether GET returned ERROR, which
// the upload wait needs to tell an earlier failure from this one.
func (r *mtlsCABundleResource) checkNoBundle(ctx context.Context, id management.ClusterID) (bool, *util.SummaryWithDetailError) {
	getResp, err := r.GetV2ClustersClusterIDCaBundleWithResponse(ctx, id)
	if serr := util.StatusOK(getResp, err, util.ReturnNilOnNotFound); serr != nil {
		return false, serr
	}

	// 404 means no bundle, or no cluster; POST reports the latter.
	if getResp.StatusCode() == http.StatusNotFound {
		return false, nil
	}

	if getResp.JSON200 == nil {
		return false, unreadableResponse(id, getResp.HTTPResponse)
	}

	if inPlace(getResp.JSON200) {
		return false, existingBundleError(id)
	}

	return getResp.JSON200.State == management.CABundleStateERROR, nil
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

	getResp, err := r.GetV2ClustersClusterIDCaBundleWithResponse(ctx, id)
	if serr := util.StatusOK(getResp, err, util.ReturnNilOnNotFound); serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	var bundle *management.CABundle
	if getResp.StatusCode() == http.StatusOK {
		if getResp.JSON200 == nil {
			serr := unreadableResponse(id, getResp.HTTPResponse)
			resp.Diagnostics.AddError(serr.Summary, serr.Detail)

			return
		}
		bundle = getResp.JSON200
	}

	if !inPlace(bundle) {
		// Create could not confirm this upload, and it may still land. Keep
		// the resource so Delete runs before the replacement is created, but
		// clear ca_bundle so the plan replaces it even if it was untainted.
		if state.State.ValueString() == statePending {
			state.CABundle = types.StringNull()
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)

			return
		}

		// Removed outside Terraform, a failed upload, or the cluster is gone.
		resp.State.RemoveResource(ctx)

		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, refreshedModel(id, state, *bundle))...)
}

// refreshedModel copies the API bundle into state. It keeps the stored
// ca_bundle when the API's holds the same certificates, and the stored
// cluster_id when it spells the same UUID, so neither forces a replacement.
// Import has no stored values.
func refreshedModel(id management.ClusterID, prior mtlsCABundleResourceModel, bundle management.CABundle) mtlsCABundleResourceModel {
	caBundle := types.StringValue(bundle.CaBundle)
	if sameCertificates(prior.CABundle.ValueString(), bundle.CaBundle) {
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
		State:     types.StringValue(string(bundle.State)),
	}
}

// ModifyPlan keeps the computed state when no argument changes. The framework
// marks computed attributes unknown when the configuration differs from the
// stored values, which happens when keepEquivalentState keeps an equivalent
// stored ca_bundle or cluster_id; that would plan an update with nothing to do.
func (r *mtlsCABundleResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}

	var plan, state mtlsCABundleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if plan.State.IsUnknown() && plan.ClusterID.Equal(state.ClusterID) && plan.CABundle.Equal(state.CABundle) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("state"), state.State)...)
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

	hadError, serr := r.hadRemovalError(ctx, id)
	if serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	gone, serr := r.deleteBundle(ctx, id)
	if serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}
	// A PENDING upload may still land; let the removal wait settle instead.
	if gone && state.State.ValueString() != statePending {
		return
	}

	tracker := &removalTracker{
		id:        id,
		threshold: config.MTLSCABundleConsistencyThreshold,
		hadError:  hadError,
		deleted:   time.Now(),
	}
	if state.State.ValueString() == statePending {
		// The API ignores a DELETE while an upload is in progress, and GET
		// returns 404 until it lands. Wait long enough for it to land.
		tracker.settle = uploadSettle
	}

	obs := newObserver(r.ClientWithResponsesInterface, id)
	if _, werr := poll(ctx, config.MTLSCABundleRemovalTimeout, obs.observe, tracker.decide, r.resendDelete(id), time.Now); werr != nil {
		resp.Diagnostics.AddError(fmt.Sprintf("Failed to wait for the removal of the mTLS CA bundle of cluster %s", id), werr.Error())
	}
}

// resendDelete returns the removal wait's resend function. It reports the
// status code (0 when the request failed) so the wait can stop on 401 and 403.
func (r *mtlsCABundleResource) resendDelete(id management.ClusterID) func(context.Context) (int, error) {
	return func(ctx context.Context) (int, error) {
		delResp, err := r.DeleteV2ClustersClusterIDCaBundleWithResponse(ctx, id)
		if err != nil {
			return 0, err
		}

		code := delResp.StatusCode()
		if code == http.StatusNoContent || code == http.StatusNotFound {
			return code, nil
		}

		return code, fmt.Errorf("status code %s: %s", http.StatusText(code), util.MaybeBody(delResp))
	}
}

// hadRemovalError reports ERROR with the bundle in place, an earlier failed
// removal, so the removal wait does not mistake it for this one.
func (r *mtlsCABundleResource) hadRemovalError(ctx context.Context, id management.ClusterID) (bool, *util.SummaryWithDetailError) {
	getResp, err := r.GetV2ClustersClusterIDCaBundleWithResponse(ctx, id)
	if serr := util.StatusOK(getResp, err, util.ReturnNilOnNotFound); serr != nil {
		return false, serr
	}

	b := getResp.JSON200

	return b != nil && b.State == management.CABundleStateERROR && inPlace(b), nil
}

// deleteBundle sends DELETE and reports whether the cluster is gone (404).
func (r *mtlsCABundleResource) deleteBundle(ctx context.Context, id management.ClusterID) (bool, *util.SummaryWithDetailError) {
	delResp, err := r.DeleteV2ClustersClusterIDCaBundleWithResponse(ctx, id)
	if serr := util.StatusOK(delResp, err, util.ReturnNilOnNotFound, noContentIsOK); serr != nil {
		return false, serr
	}

	return delResp.StatusCode() == http.StatusNotFound, nil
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
