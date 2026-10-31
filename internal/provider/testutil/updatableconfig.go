package testutil

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/clusters"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/config"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/delegatedentities"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/flow"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/invitations"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/mtlscabundles"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/privateconnections"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/privateconnectionsv2"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/regionsv2"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/roles"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/sql"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/teams"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/users"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/workspacegroups"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/workspaces"
	"github.com/zclconf/go-cty/cty"
)

// UpdatableConfig is the convenience for updating the config *.tf examples.
// This enables overriding values like an API key of the provider for testing purposes.
type UpdatableConfig string

// AttributeSetter is a type for setting an hcl attribute for a provider, data source, or resource.
type AttributeSetter func(name string, val cty.Value) UpdatableConfig

func (uc UpdatableConfig) WithPrivateConnectionGetDataSource(privateConnectionName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(privateconnections.DataSourceGetName), privateConnectionName})
}

func (uc UpdatableConfig) WithPrivateConnectionListDataSource(privateConnectionListName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(privateconnections.DataSourceListName), privateConnectionListName})
}

func (uc UpdatableConfig) WithUserGetDataSource(userName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(users.DataSourceGetName), userName})
}

func (uc UpdatableConfig) WithUserListDataSource(userListName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(users.DataSourceListName), userListName})
}

func (uc UpdatableConfig) WithWorkspaceGroupGetDataSource(workspaceGroupName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(workspacegroups.DataSourceGetName), workspaceGroupName})
}

func (uc UpdatableConfig) WithWorkspaceGetDataSource(workspaceName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(workspaces.DataSourceGetName), workspaceName})
}

func (uc UpdatableConfig) WithWorkspaceListDataSource(workspaceListName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(workspaces.DataSourceListName), workspaceListName})
}

func (uc UpdatableConfig) WithWorkspaceResource(workspaceName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(workspaces.ResourceName), workspaceName})
}

func (uc UpdatableConfig) WithWorkspaceGroupResource(workspaceGroupName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(workspacegroups.ResourceName), workspaceGroupName})
}

func (uc UpdatableConfig) WithPrivateConnectionResource(privateConnectionName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(privateconnections.ResourceName), privateConnectionName})
}

func (uc UpdatableConfig) WithPrivateConnectionV2Resource(privateConnectionName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(privateconnectionsv2.ResourceName), privateConnectionName})
}

func (uc UpdatableConfig) WithUserResource(userName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(users.ResourceName), userName})
}

func (uc UpdatableConfig) WithInvitationGetDataSource(invitationName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(invitations.DataSourceGetName), invitationName})
}

func (uc UpdatableConfig) WithInvitationListDataSource(invitationListName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(invitations.DataSourceListName), invitationListName})
}

func (uc UpdatableConfig) WithTeamGetDataSource(teamName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(teams.DataSourceGetName), teamName})
}

func (uc UpdatableConfig) WithTeamListDataSource(teamListName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(teams.DataSourceListName), teamListName})
}

func (uc UpdatableConfig) WithTeamResource(teamName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(teams.ResourceName), teamName})
}

func (uc UpdatableConfig) WithUserRoleResource(userRoleName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(roles.UserRoleGrantResourceName), userRoleName})
}

func (uc UpdatableConfig) WithUserRolesResource(userRolesName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(roles.UserRolesGrantResourceName), userRolesName})
}

func (uc UpdatableConfig) WithTeamRoleResource(teamRoleName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(roles.TeamRoleGrantResourceName), teamRoleName})
}

func (uc UpdatableConfig) WithTeamRolesResource(teamRolesName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(roles.TeamRolesGrantResourceName), teamRolesName})
}

func (uc UpdatableConfig) WithFlowInstanceGetDataSource(flowInstanceName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(flow.DataSourceGetName), flowInstanceName})
}

func (uc UpdatableConfig) WithFlowInstanceListDataSource(flowInstanceListName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(flow.DataSourceListName), flowInstanceListName})
}

func (uc UpdatableConfig) WithFlowInstanceResource(flowInstanceName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(flow.ResourceName), flowInstanceName})
}

func (uc UpdatableConfig) WithRoleResource(roleName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(roles.RoleResourceName), roleName})
}

func (uc UpdatableConfig) WithSQLExecuteResource(sqlExecuteName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(sql.ResourceName), sqlExecuteName})
}

func (uc UpdatableConfig) WithClusterGetDataSource(clusterName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(clusters.DataSourceGetName), clusterName})
}

func (uc UpdatableConfig) WithClusterListDataSource(clusterListName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(clusters.DataSourceListName), clusterListName})
}

func (uc UpdatableConfig) WithClusterResource(clusterName string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(clusters.ResourceName), clusterName})
}

func (uc UpdatableConfig) WithMTLSCABundleResource(name string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(mtlscabundles.ResourceName), name})
}

func (uc UpdatableConfig) WithClusterIdentityDataSource(name string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(delegatedentities.DataSourceIdentityName), name})
}

func (uc UpdatableConfig) WithRegionCmekInfoDataSource(name string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(regionsv2.DataSourceCmekInfoName), name})
}

func (uc UpdatableConfig) WithDelegatedEntityResource(name string) AttributeSetter {
	return withAttribute(uc, config.ResourceTypeName, []string{resourceTypeName(delegatedentities.ResourceName), name})
}

func (uc UpdatableConfig) WithSQLQueryDataSource(sqlQueryName string) AttributeSetter {
	return withAttribute(uc, config.DataSourceTypeName, []string{dataSourceTypeName(sql.DataSourceName), sqlQueryName})
}

// WithAPIKey extends the config with the API key if the key is not empty.
func (uc UpdatableConfig) WithAPIKey(apiKey string) UpdatableConfig {
	if apiKey == "" || uc == "" {
		return uc
	}

	return withAttribute(uc, config.ProviderTypeName, []string{config.ProviderName})(
		config.APIKeyAttribute, cty.StringVal(apiKey),
	)
}

// WithAPIKeyPath extends the config with the API key path.
func (uc UpdatableConfig) WithAPIKeyPath(apiKeyPath string) UpdatableConfig {
	return withAttribute(uc, config.ProviderTypeName, []string{config.ProviderName})(
		config.APIKeyPathAttribute, cty.StringVal(apiKeyPath),
	)
}

// WithAPIServiceURL extends the config with the API service url if the url is not empty.
func (uc UpdatableConfig) WithAPIServiceURL(url string) UpdatableConfig {
	if url == "" || uc == "" {
		return uc
	}

	return withAttribute(uc, config.ProviderTypeName, []string{config.ProviderName})(
		config.APIServiceURLAttribute, cty.StringVal(url),
	)
}

// String shows the resulting *.tf config with all the overrides applied.
func (uc UpdatableConfig) String() string {
	return string(uc)
}

// WithIntegrationSafeguards sets a short expires_at on every workspace group and
// cluster in the config, and names those clusters config.TestClusterName.
// Workspaces that still use the example name workspace-1 are renamed the same way,
// because the clusters API reports that workspace name.
// Configs that create neither are returned unchanged.
func (uc UpdatableConfig) WithIntegrationSafeguards(expiresAt string) UpdatableConfig {
	file, diags := hclwrite.ParseConfig([]byte(uc), "", hcl.InitialPos)
	if diags.HasErrors() {
		panic(diags)
	}

	changed := false
	expires := cty.StringVal(expiresAt)
	clusterName := cty.StringVal(config.TestClusterName)

	for _, block := range file.Body().Blocks() {
		if applyIntegrationSafeguard(block, expires, clusterName) {
			changed = true
		}
	}

	if !changed {
		return uc
	}

	return UpdatableConfig(file.Bytes())
}

// applyIntegrationSafeguard sets a short expiration on example workspace groups
// and clusters, and renames example workspaces to the test cluster name.
func applyIntegrationSafeguard(block *hclwrite.Block, expires, clusterName cty.Value) bool {
	labels := block.Labels()
	if block.Type() != config.ResourceTypeName || len(labels) == 0 {
		return false
	}

	switch labels[0] {
	case resourceTypeName(workspacegroups.ResourceName):
		_ = block.Body().SetAttributeValue("expires_at", expires)

		return true
	case resourceTypeName(clusters.ResourceName):
		_ = block.Body().SetAttributeValue("expires_at", expires)
		_ = block.Body().SetAttributeValue("name", clusterName)

		return true
	case resourceTypeName(workspaces.ResourceName):
		return renameExampleWorkspace(block, clusterName)
	default:
		return false
	}
}

func renameExampleWorkspace(block *hclwrite.Block, clusterName cty.Value) bool {
	current, ok := hclStringLiteral(block.Body().GetAttribute("name"))
	if !ok || current != config.TestWorkspaceName {
		return false
	}

	_ = block.Body().SetAttributeValue("name", clusterName)

	return true
}

func hclStringLiteral(attr *hclwrite.Attribute) (string, bool) {
	if attr == nil {
		return "", false
	}

	raw := strings.TrimSpace(string(attr.Expr().BuildTokens(nil).Bytes()))
	value, err := strconv.Unquote(raw)
	if err != nil {
		return "", false
	}

	return value, true
}

// withAttribute accesses a resource, data source, or a provider defined by the typeName and labels,
// that is a part of the updatable config and returns a function that enables setting an attribute.
//
// This enables reading *.tf files from examples and, in tests, overriding values like
// an API key of the provider.
func withAttribute(uc UpdatableConfig, typeName string, labels []string) AttributeSetter {
	return func(attributeName string, val cty.Value) UpdatableConfig {
		file, diags := hclwrite.ParseConfig([]byte(uc), "", hcl.InitialPos)
		if diags.HasErrors() {
			panic(diags)
		}

		block := file.Body().FirstMatchingBlock(typeName, labels)
		if block == nil {
			message := fmt.Sprintf("config file should contain a block with %s %s to add or update an attribute",
				typeName, strings.Join(labels, "."),
			)
			panic(message)
		}
		_ = block.Body().SetAttributeValue(attributeName, val)

		return UpdatableConfig(file.Bytes())
	}
}

func resourceTypeName(name string) string {
	return strings.Join([]string{config.ProviderName, name}, "_")
}

func dataSourceTypeName(name string) string {
	return strings.Join([]string{config.ProviderName, name}, "_")
}

// WithoutOutputs drops output blocks from an HCL config. An ImportState step
// runs in a separate working directory with only the imported resource, so
// outputs referencing other resources (such as a cluster) evaluate to null and
// cause the test harness to fail with "unexpected output type: <nil>".
func WithoutOutputs(cfg string) string {
	file, diags := hclwrite.ParseConfig([]byte(cfg), "", hcl.InitialPos)
	if diags.HasErrors() {
		panic(diags)
	}

	for _, block := range file.Body().Blocks() {
		if block.Type() == "output" {
			file.Body().RemoveBlock(block)
		}
	}

	return string(file.Bytes())
}
