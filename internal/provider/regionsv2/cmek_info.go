package regionsv2

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/config"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
)

const (
	DataSourceCmekInfoName = "region_cmek_info"
)

// regionCmekInfoDataSource is the data source implementation.
type regionCmekInfoDataSource struct {
	management.ClientWithResponsesInterface
}

// regionCmekInfoDataSourceModel maps the data source schema data.
type regionCmekInfoDataSourceModel struct {
	ID            types.String        `tfsdk:"id"`
	CloudProvider types.String        `tfsdk:"cloud_provider"`
	RegionName    types.String        `tfsdk:"region_name"`
	Aws           *cmekInfoAWSModel   `tfsdk:"aws"`
	Azure         *cmekInfoAzureModel `tfsdk:"azure"`
	Gcp           *cmekInfoGCPModel   `tfsdk:"gcp"`
}

type cmekInfoAWSModel struct {
	AccountIDs         types.List                  `tfsdk:"account_ids"`
	KeyPolicyStatement *awsKeyPolicyStatementModel `tfsdk:"key_policy_statement"`
}

type awsKeyPolicyStatementModel struct {
	Sid       types.String                         `tfsdk:"sid"`
	Effect    types.String                         `tfsdk:"effect"`
	Action    types.List                           `tfsdk:"action"`
	Resource  types.String                         `tfsdk:"resource"`
	Principal *awsKeyPolicyStatementPrincipalModel `tfsdk:"principal"`
}

type awsKeyPolicyStatementPrincipalModel struct {
	AWS types.List `tfsdk:"aws"`
}

type cmekInfoAzureModel struct {
	AppClientIDs types.List   `tfsdk:"app_client_ids"`
	RequiredRole types.String `tfsdk:"required_role"`
}

type cmekInfoGCPModel struct {
	ManagerServiceAccount types.String `tfsdk:"manager_service_account"`
	ManagerPermissions    types.List   `tfsdk:"manager_permissions"`
	ServiceAgents         types.List   `tfsdk:"service_agents"`
	ServiceAgentRole      types.String `tfsdk:"service_agent_role"`
}

var _ datasource.DataSourceWithConfigure = &regionCmekInfoDataSource{}

// NewDataSourceCmekInfo is a helper function to simplify the provider implementation.
func NewDataSourceCmekInfo() datasource.DataSource {
	return &regionCmekInfoDataSource{}
}

// Metadata returns the data source type name.
func (d *regionCmekInfoDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = util.DataSourceTypeName(req, DataSourceCmekInfoName)
}

// Schema defines the schema for the data source.
func (d *regionCmekInfoDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Retrieve the SingleStore identities that must be authorized on your customer-managed encryption key (CMEK) " +
			"before creating a cluster with `cmek_id` in the specified cloud provider and region. " +
			"Only the object matching the requested cloud provider (`aws`, `azure`, or `gcp`) is populated; the others are null. " +
			"A region may be served by multiple SingleStore deployments, so all identities in the response must be authorized.",
		Attributes: map[string]schema.Attribute{
			config.IDAttribute: schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The unique identifier for this CMEK info lookup (`<cloud_provider>/<region_name>`).",
			},
			"cloud_provider": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The cloud provider hosting the region. Possible values are `AWS`, `Azure`, and `GCP`.",
				Validators: []validator.String{
					stringvalidator.OneOf(
						string(management.CloudProviderAWS),
						string(management.CloudProviderAzure),
						string(management.CloudProviderGCP),
					),
				},
			},
			"region_name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The region code name used with the cloud provider, as returned in `region_name` by `singlestoredb_regions_v2` (for example, `us-east-1`, `eastus`, or `us-central1`).",
				Validators: []validator.String{
					stringvalidator.RegexMatches(regexp.MustCompile(`^\S(.*\S)?$`), "must not be blank or have leading or trailing whitespace"),
				},
			},
			"aws": schema.SingleNestedAttribute{
				Computed:            true,
				MarkdownDescription: "AWS KMS key setup information. Populated only when `cloud_provider` is `AWS`.",
				Attributes: map[string]schema.Attribute{
					"account_ids": schema.ListAttribute{
						ElementType:         types.StringType,
						Computed:            true,
						MarkdownDescription: "SingleStore AWS account IDs that must be allowed to use the KMS key.",
					},
					"key_policy_statement": schema.SingleNestedAttribute{
						Computed:            true,
						MarkdownDescription: "A statement to add to the KMS key policy that grants the SingleStore accounts use of the key.",
						Attributes: map[string]schema.Attribute{
							"sid": schema.StringAttribute{
								Computed:            true,
								MarkdownDescription: "The statement identifier.",
							},
							"effect": schema.StringAttribute{
								Computed:            true,
								MarkdownDescription: "The statement effect (for example, `Allow`).",
							},
							"action": schema.ListAttribute{
								ElementType:         types.StringType,
								Computed:            true,
								MarkdownDescription: "The KMS actions the SingleStore accounts are allowed to perform.",
							},
							"resource": schema.StringAttribute{
								Computed:            true,
								MarkdownDescription: "The resource the statement applies to (for example, `*`).",
							},
							"principal": schema.SingleNestedAttribute{
								Computed:            true,
								MarkdownDescription: "The principals the KMS key policy statement applies to.",
								Attributes: map[string]schema.Attribute{
									"aws": schema.ListAttribute{
										ElementType:         types.StringType,
										Computed:            true,
										MarkdownDescription: "ARNs of the SingleStore AWS accounts.",
									},
								},
							},
						},
					},
				},
			},
			"azure": schema.SingleNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Azure Key Vault key setup information. Populated only when `cloud_provider` is `Azure`.",
				Attributes: map[string]schema.Attribute{
					"app_client_ids": schema.ListAttribute{
						ElementType:         types.StringType,
						Computed:            true,
						MarkdownDescription: "Client IDs of the SingleStore CMEK application. Grant admin consent in your tenant and assign `required_role` on your key vault to each application.",
					},
					"required_role": schema.StringAttribute{
						Computed:            true,
						MarkdownDescription: "The Azure role to assign to the SingleStore CMEK application on your key vault (for example, `Key Vault Crypto User`).",
					},
				},
			},
			"gcp": schema.SingleNestedAttribute{
				Computed:            true,
				MarkdownDescription: "GCP Cloud KMS key setup information. Populated only when `cloud_provider` is `GCP`.",
				Attributes: map[string]schema.Attribute{
					"manager_service_account": schema.StringAttribute{
						Computed:            true,
						MarkdownDescription: "The SingleStore Manager service account that needs `manager_permissions` on the key to validate it.",
					},
					"manager_permissions": schema.ListAttribute{
						ElementType:         types.StringType,
						Computed:            true,
						MarkdownDescription: "Permissions to grant (via a custom role) to `manager_service_account` on the key.",
					},
					"service_agents": schema.ListAttribute{
						ElementType:         types.StringType,
						Computed:            true,
						MarkdownDescription: "SingleStore storage and compute service agents that need `service_agent_role` on the key.",
					},
					"service_agent_role": schema.StringAttribute{
						Computed:            true,
						MarkdownDescription: "The role to grant to each of the `service_agents` on the key (for example, `roles/cloudkms.cryptoKeyEncrypterDecrypter`).",
					},
				},
			},
		},
	}
}

// Read refreshes the Terraform state with the latest data.
func (d *regionCmekInfoDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var data regionCmekInfoDataSourceModel
	diags := req.Config.Get(ctx, &data)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	cloudProvider := data.CloudProvider.ValueString()
	regionName := data.RegionName.ValueString()

	cmekResp, err := d.GetV2RegionsCmekInfoWithResponse(ctx, &management.GetV2RegionsCmekInfoParams{
		Provider: management.CloudProvider(cloudProvider),
		Region:   regionName,
	})
	if serr := util.StatusOK(cmekResp, err, cmekInfoNotFound(cmekResp, cloudProvider, regionName)); serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	if cmekResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Region CMEK info read failed",
			fmt.Sprintf("Management API returned no CMEK information for cloud provider %q and region %q. %s", cloudProvider, regionName, config.ContactSupportErrorDetail),
		)

		return
	}

	// Every attribute is computed, so a response for the wrong provider or
	// without the requested block would otherwise be stored as all-null
	// outputs and surface later as a broken KMS key policy.
	if serr := validateCmekInfo(cmekResp.JSON200, cloudProvider, regionName); serr != nil {
		resp.Diagnostics.AddError(serr.Summary, serr.Detail)

		return
	}

	result, mapDiags := toRegionCmekInfoModel(ctx, data.CloudProvider, data.RegionName, cmekResp.JSON200)
	resp.Diagnostics.Append(mapDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	diags = resp.State.Set(ctx, &result)
	resp.Diagnostics.Append(diags...)
}

// Configure adds the provider configured client to the data source.
func (d *regionCmekInfoDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	d.ClientWithResponsesInterface = req.ProviderData.(management.ClientWithResponsesInterface)
}

// cmekInfoNotFound reports 404 with the API body, which tells an unknown
// region apart from a region that does not support CMEK.
func cmekInfoNotFound(cmekResp util.StatusCoder, cloudProvider, regionName string) util.StatusOKOption {
	return func(code int) (bool, *util.SummaryWithDetailError) {
		if code != http.StatusNotFound {
			return false, nil
		}

		return true, &util.SummaryWithDetailError{
			Summary: "Region CMEK info not found",
			Detail: fmt.Sprintf("CMEK information was not found for cloud provider %q and region %q. Verify that the cloud_provider and region_name are valid and support CMEK.\n\nSingleStore API response body: %s",
				cloudProvider, regionName, util.MaybeBody(cmekResp)),
		}
	}
}

func validateCmekInfo(info *management.CMEKInfo, cloudProvider, regionName string) *util.SummaryWithDetailError {
	if !strings.EqualFold(string(info.Provider), cloudProvider) {
		return &util.SummaryWithDetailError{
			Summary: "Region CMEK info read failed",
			Detail: fmt.Sprintf("Management API returned CMEK information for cloud provider %q when %q was requested (region %q). %s",
				info.Provider, cloudProvider, regionName, config.ContactSupportErrorDetail),
		}
	}

	var present bool
	switch management.CloudProvider(cloudProvider) {
	case management.CloudProviderAWS:
		present = info.Aws != nil
	case management.CloudProviderAzure:
		present = info.Azure != nil
	case management.CloudProviderGCP:
		present = info.Gcp != nil
	}

	if !present {
		return &util.SummaryWithDetailError{
			Summary: "Region CMEK info read failed",
			Detail: fmt.Sprintf("Management API returned no %s key setup information for region %q. %s",
				cloudProvider, regionName, config.ContactSupportErrorDetail),
		}
	}

	return nil
}

func toRegionCmekInfoModel(ctx context.Context, cloudProvider, regionName types.String, info *management.CMEKInfo) (regionCmekInfoDataSourceModel, diag.Diagnostics) {
	var diags diag.Diagnostics

	result := regionCmekInfoDataSourceModel{
		ID:            types.StringValue(fmt.Sprintf("%s/%s", cloudProvider.ValueString(), regionName.ValueString())),
		CloudProvider: cloudProvider,
		RegionName:    regionName,
	}

	provider := management.CloudProvider(cloudProvider.ValueString())

	if provider == management.CloudProviderAWS && info.Aws != nil {
		accountIDs, d := stringSliceToList(ctx, info.Aws.AccountIDs)
		diags.Append(d...)
		actions, d := stringSliceToList(ctx, info.Aws.KeyPolicyStatement.Action)
		diags.Append(d...)
		principalsAWS, d := stringSliceToList(ctx, info.Aws.KeyPolicyStatement.Principal.AWS)
		diags.Append(d...)

		result.Aws = &cmekInfoAWSModel{
			AccountIDs: accountIDs,
			KeyPolicyStatement: &awsKeyPolicyStatementModel{
				Sid:      types.StringValue(info.Aws.KeyPolicyStatement.Sid),
				Effect:   types.StringValue(info.Aws.KeyPolicyStatement.Effect),
				Action:   actions,
				Resource: types.StringValue(info.Aws.KeyPolicyStatement.Resource),
				Principal: &awsKeyPolicyStatementPrincipalModel{
					AWS: principalsAWS,
				},
			},
		}
	}

	if provider == management.CloudProviderAzure && info.Azure != nil {
		appClientIDs, d := stringSliceToList(ctx, info.Azure.AppClientIDs)
		diags.Append(d...)

		result.Azure = &cmekInfoAzureModel{
			AppClientIDs: appClientIDs,
			RequiredRole: types.StringValue(info.Azure.RequiredRole),
		}
	}

	if provider == management.CloudProviderGCP && info.Gcp != nil {
		managerPermissions, d := stringSliceToList(ctx, info.Gcp.ManagerPermissions)
		diags.Append(d...)
		serviceAgents, d := stringSliceToList(ctx, info.Gcp.ServiceAgents)
		diags.Append(d...)

		result.Gcp = &cmekInfoGCPModel{
			ManagerServiceAccount: types.StringValue(info.Gcp.ManagerServiceAccount),
			ManagerPermissions:    managerPermissions,
			ServiceAgents:         serviceAgents,
			ServiceAgentRole:      types.StringValue(info.Gcp.ServiceAgentRole),
		}
	}

	return result, diags
}

func stringSliceToList(ctx context.Context, s []string) (types.List, diag.Diagnostics) {
	if s == nil {
		s = []string{}
	}

	return types.ListValueFrom(ctx, types.StringType, s)
}
