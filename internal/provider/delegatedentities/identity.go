package delegatedentities

import (
	"context"
	"fmt"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/config"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
)

const (
	DataSourceIdentityName = "cluster_identity"
)

// clusterIdentityDataSource is the data source implementation.
type clusterIdentityDataSource struct {
	management.ClientWithResponsesInterface
}

// clusterIdentityDataSourceModel maps cluster identity schema data.
type clusterIdentityDataSourceModel struct {
	ID        types.String `tfsdk:"id"`
	ClusterID types.String `tfsdk:"cluster_id"`
	Identity  types.String `tfsdk:"identity"`
}

var _ datasource.DataSourceWithConfigure = &clusterIdentityDataSource{}

// NewDataSourceIdentity is a helper function to simplify the provider implementation.
func NewDataSourceIdentity() datasource.DataSource {
	return &clusterIdentityDataSource{}
}

// Metadata returns the data source type name.
func (d *clusterIdentityDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = util.DataSourceTypeName(req, DataSourceIdentityName)
}

// Schema defines the schema for the data source.
func (d *clusterIdentityDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Retrieve the cloud workload identity associated with a cluster's workspace group. " +
			"Use the returned `identity` ARN in your cloud provider IAM trust policy (for example, `Principal.AWS` on AWS). " +
			"Cloud workload identity is available on AWS dedicated clusters (not Shared Edition) and is currently in preview.",
		Attributes: map[string]schema.Attribute{
			config.IDAttribute: schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The unique identifier of the cluster.",
			},
			"cluster_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The unique identifier of the cluster whose workspace group cloud workload identity to retrieve.",
				Validators:          []validator.String{util.NewUUIDValidator()},
			},
			"identity": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The cloud workload identity bound to the cluster's workspace group (for example, an AWS IAM role ARN).",
			},
		},
	}
}

// Read refreshes the Terraform state with the latest data.
func (d *clusterIdentityDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var data clusterIdentityDataSourceModel
	diags := req.Config.Get(ctx, &data)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	clusterID, perr := util.ParseClusterID(data.ClusterID.ValueString())
	if perr != nil {
		resp.Diagnostics.AddError(perr.Summary, perr.Detail)

		return
	}

	identityResp, err := d.GetV2ClustersClusterIDIdentityWithResponse(ctx, clusterID)
	if serr := util.StatusOK(identityResp, err, util.ReturnNilOnNotFound, delegatedEntityStatusOption(identityResp)); serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	if identityResp.StatusCode() == http.StatusNotFound {
		resp.Diagnostics.AddError(
			"Cluster not found",
			fmt.Sprintf("Cluster %s was not found. Verify that the cluster_id is correct and belongs to your organization.", clusterID),
		)

		return
	}

	if identityResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Cluster identity read failed",
			fmt.Sprintf("Management API returned no cloud workload identity for cluster %s. %s", clusterID, config.ContactSupportErrorDetail),
		)

		return
	}

	result := clusterIdentityDataSourceModel{
		ID:        data.ClusterID,
		ClusterID: data.ClusterID,
		Identity:  types.StringValue(identityResp.JSON200.Identity),
	}

	diags = resp.State.Set(ctx, &result)
	resp.Diagnostics.Append(diags...)
}

// Configure adds the provider configured client to the data source.
func (d *clusterIdentityDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	d.ClientWithResponsesInterface = req.ProviderData.(management.ClientWithResponsesInterface)
}
