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
			"state": schema.StringAttribute{
				Computed: true,
				PlanModifiers: []planmodifier.String{
					replaceIfPending{},
				},
				MarkdownDescription: "The state of the CA bundle: `UPLOADED` when it is in place, or `ERROR` when its removal failed and it is still in place. " +
					"`PENDING` means Terraform could not confirm the upload; the resource is then replaced on the next apply unless the upload has landed.",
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
	last, werr := poll(ctx, config.MTLSCABundleUploadTimeout, obs.observe, tracker.decide, nil, time.Now)
	plan.ID = types.StringValue(id.String())
	plan.State = types.StringValue(string(management.CABundleStateUPLOADED))
	if werr != nil {
		recordFailedUpload(ctx, resp, plan, werr, last)

		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// recordFailedUpload reports a failed upload wait. An upload that may still
// land is recorded as PENDING with the intended bundle, so Terraform taints
// it and the next apply removes it before uploading again; leaving it out of
// state would make the next create fail with 409. Delete removes only this
// bundle, so recording it is safe even if another one is in place.
func recordFailedUpload(ctx context.Context, resp *resource.CreateResponse, plan mtlsCABundleResourceModel, werr error, last observation) {
	summary := fmt.Sprintf("Failed to wait for the mTLS CA bundle of cluster %s", plan.ID.ValueString())
	var final finalUploadError
	if errors.As(werr, &final) {
		resp.Diagnostics.AddError(summary, werr.Error())

		return
	}

	detail := werr.Error() + ". Terraform recorded the bundle as PENDING; the next apply removes it if it lands and uploads it again."
	if inPlace(last.bundle) && !bundleMatches(last.bundle.CaBundle, plan.CABundle.ValueString()) {
		detail += " A different CA bundle is in place; Terraform does not remove it."
	}
	plan.State = types.StringValue(statePending)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	resp.Diagnostics.AddError(summary, detail)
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
	// 404 means no bundle, or no cluster; POST reports the latter.
	o, serr := r.getBundle(ctx, id)
	if serr != nil {
		return false, serr
	}

	if inPlace(o.bundle) {
		return false, existingBundleError(id)
	}

	return o.bundle != nil && o.bundle.State == management.CABundleStateERROR, nil
}

// getBundle reads the bundle once: 200 with a JSON body, or 404. Anything
// else is an error.
func (r *mtlsCABundleResource) getBundle(ctx context.Context, id management.ClusterID) (observation, *util.SummaryWithDetailError) {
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

	o, serr := r.getBundle(ctx, id)
	if serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	imported := state.CABundle.IsNull()
	if !inPlace(o.bundle) {
		var found bool
		if o, found = r.readAbsent(ctx, resp, state, id); !found {
			return
		}
	}

	if !imported && !bundleMatches(o.bundle.CaBundle, state.CABundle.ValueString()) {
		// Keep the expected bundle in state rather than adopting another
		// upload: replacing it would delete someone else's bundle, and
		// Delete refuses to.
		resp.Diagnostics.AddWarning("A different mTLS CA bundle is in place", fmt.Sprintf(
			"A different CA bundle is in place for the workspace group of cluster %s. Terraform keeps the bundle it uploaded in state "+
				"and does not remove the other one, so destroying or replacing this resource fails. %s", id, conflictRemedy(id)))

		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, refreshedModel(id, state, *o.bundle))...)
}

// readAbsent handles a read with nothing in place. It reports whether a
// bundle is in place after all, with the observation that shows it.
func (r *mtlsCABundleResource) readAbsent(
	ctx context.Context, resp *resource.ReadResponse, state mtlsCABundleResourceModel, id management.ClusterID,
) (observation, bool) {
	switch {
	case state.State.ValueString() == statePending:
		// Create could not confirm this upload, and it may still land, so an
		// absence proves nothing. The state attribute plans the replacement,
		// and Delete waits for a late upload first.
		return observation{}, false
	case state.CABundle.IsNull():
		// Import of a group with no bundle.
		resp.State.RemoveResource(ctx)

		return observation{}, false
	}

	// Removed outside Terraform, a failed upload, or the cluster is gone. A
	// single 404 can be transient, so confirm it before dropping the
	// resource, which would upload the bundle again.
	o, err := r.confirmAbsence(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError(fmt.Sprintf("Failed to read the mTLS CA bundle of cluster %s", id), err.Error())

		return o, false
	}

	if !inPlace(o.bundle) {
		resp.State.RemoveResource(ctx)

		return o, false
	}

	return o, true
}

// confirmAbsence polls until nothing has been in place for several
// consecutive polls, or a bundle is in place again, and returns the last
// observation.
func (r *mtlsCABundleResource) confirmAbsence(ctx context.Context, id management.ClusterID) (observation, error) {
	tracker := &absenceTracker{threshold: config.MTLSCABundleConsistencyThreshold}
	obs := newObserver(r.ClientWithResponsesInterface, id)

	return poll(ctx, absenceTimeout, obs.observe, tracker.decide, nil, time.Now)
}

// refreshedModel copies the API bundle into state. It keeps the stored
// ca_bundle when the API's holds the same certificates, and the stored
// cluster_id when it spells the same UUID. keepEquivalentState already
// prevents a replacement; keeping the values here also keeps -refresh-only
// from reporting them as changed outside Terraform. Import has no stored
// values.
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

	tracker := &removalTracker{
		id:        id,
		want:      state.CABundle.ValueString(),
		threshold: config.MTLSCABundleConsistencyThreshold,
	}
	if state.State.ValueString() == statePending {
		// The upload may still land: GET returns 404 until it does, and the
		// API ignores a DELETE until then. Wait long enough for it to land.
		tracker.settleUntil = time.Now().Add(uploadSettle)
	}

	send := func(ctx context.Context) (int, error) {
		code, err := r.sendDelete(ctx, id)
		if err != nil {
			tracker.deleteFailed()
		}

		return code, err
	}

	obs := newObserver(r.ClientWithResponsesInterface, id)
	if _, werr := poll(ctx, config.MTLSCABundleRemovalTimeout, obs.observe, tracker.decide, send, time.Now); werr != nil {
		resp.Diagnostics.AddError(fmt.Sprintf("Failed to remove the mTLS CA bundle of cluster %s", id), werr.Error())
	}
}

// sendDelete sends DELETE and reports the status code (0 when the request
// failed) so the wait can stop on 401 and 403. 404 means a missing or
// terminated cluster; the wait's next GET tells.
func (r *mtlsCABundleResource) sendDelete(ctx context.Context, id management.ClusterID) (int, error) {
	delResp, err := r.DeleteV2ClustersClusterIDCaBundleWithResponse(ctx, id)
	if err != nil {
		return 0, err
	}

	code := delResp.StatusCode()
	if code == http.StatusNoContent {
		return code, nil
	}

	return code, fmt.Errorf("status code %s: %s", http.StatusText(code), util.MaybeBody(delResp))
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
