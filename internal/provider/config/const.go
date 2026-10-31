package config

import (
	"fmt"
	"strings"
	"time"
)

const (
	// APIKeyAttribute defines the API key as a part of the provider configuration.
	APIKeyAttribute = "api_key"
	// APIServiceURLAttribute defines the Management API server URL part of the provider configuration.
	APIServiceURLAttribute = "api_service_url"
	// IDAttribute is the idiomatic Terraform ID attribute.
	IDAttribute = "id"
	// WorkspaceGroupIDAttribute is the attribute of a workspace group list data source.
	WorkspaceGroupIDAttribute = "workspace_group_id"
	// APIServiceURL is the default URL for the SingleStore Management API service.
	APIServiceURL = "https://api.singlestore.com"
	// EnvAPIKey is the environmental variable for fetching the API key.
	EnvAPIKey = "SINGLESTOREDB_API_KEY"
	// ProviderName is the name of the provider.
	ProviderName = "singlestoredb"
	// HTTPRequestTimeout limits all the calls to Management API by 10 seconds.
	HTTPRequestTimeout = time.Second * 10
	// WorkspaceGroupCreationTimeout limits the workspace group creation time.
	WorkspaceGroupCreationTimeout = time.Hour
	// WorkspaceGroupUpdateTimeout limits the workspace group update time. Updates
	// wait for the Management API to reflect the change, which for firewall ranges
	// happens asynchronously.
	WorkspaceGroupUpdateTimeout = 10 * time.Minute
	// WorkspaceReadTimeout limits the workspace creation time.
	WorkspaceReadTimeout = 10 * time.Minute
	// WorkspaceCreationTimeout limits the workspace creation time.
	WorkspaceCreationTimeout = 5 * time.Hour
	// WorkspaceResumeTimeout limits the workspace resume time.
	WorkspaceResumeTimeout = 6 * time.Hour
	// ClusterUpdateTimeout limits a cluster suspend, resume, scale, or other configuration change.
	ClusterUpdateTimeout = 6 * time.Hour
	// ClusterDeletionTimeout limits the wait for a deleted cluster to terminate.
	ClusterDeletionTimeout = time.Hour
	// WorkspaceScaleTakesAtLeast ensures the least required time for scaling.
	WorkspaceScaleTakesAtLeast = 30 * time.Second
	// PrivateConnectionCreationTimeout limits the private connection creation time.
	PrivateConnectionCreationTimeout = 10 * time.Minute
	// MTLSCABundleUploadTimeout limits the wait for an uploaded mTLS CA bundle to be in place.
	MTLSCABundleUploadTimeout = 10 * time.Minute
	// MTLSCABundleRemovalTimeout limits the wait for a removed mTLS CA bundle to be gone.
	MTLSCABundleRemovalTimeout = 5 * time.Minute
	// DelegatedEntityCreationTimeout limits the wait for a delegated entity to appear after create.
	DelegatedEntityCreationTimeout = 5 * time.Minute
	// PortalAPIKeysPageRedirect redirects to the API keys page of the default organization.
	PortalAPIKeysPageRedirect = "https://portal.singlestore.com/organizations/org-id/api-keys" //nolint:gosec
	// SupportURL directs to SingleStore support.
	SupportURL = "https://www.singlestore.com/support/"
	// ProviderNewIssueURL  direct to creating a GitHub issue for the provider.
	ProviderNewIssueURL = "https://github.com/singlestore-labs/terraform-provider-singlestoredb/issues/new"
	// RegionsDataSourceDeprecationMessage is shown when singlestoredb_regions is used.
	// v1.0.0, the first release on or after August 20, 2027, removes the data source.
	RegionsDataSourceDeprecationMessage = "Use the singlestoredb_regions_v2 data source instead. This data source is removed in v1.0.0, the first release on or after August 20, 2027."
	// MigratingGuideURL points to the guide for moving workspace resources onto singlestoredb_cluster.
	// It is pinned to the release tag that first ships the guide, so the link survives if the file moves on master.
	MigratingGuideURL = "https://github.com/singlestore-labs/terraform-provider-singlestoredb/blob/v0.2.0/MIGRATING.md"
	// WorkspaceResourceDeprecationMessage is printed on every plan that uses
	// singlestoredb_workspace or singlestoredb_workspace_group.
	WorkspaceResourceDeprecationMessage = "Use singlestoredb_cluster instead. This resource is removed in v1.0.0, the first release on or after August 20, 2027. To move an existing deployment without recreating it, see " + MigratingGuideURL
	// WorkspaceDataSourceDeprecationMessage is printed on every plan that uses
	// singlestoredb_workspace, singlestoredb_workspaces, singlestoredb_workspace_group,
	// or singlestoredb_workspace_groups.
	WorkspaceDataSourceDeprecationMessage = "Use singlestoredb_cluster or singlestoredb_clusters instead. This data source is removed in v1.0.0, the first release on or after August 20, 2027. See " + MigratingGuideURL
	// WorkspaceResourceDeprecationMarkdown is the documentation form of WorkspaceResourceDeprecationMessage.
	WorkspaceResourceDeprecationMarkdown = "**Deprecated:** use `singlestoredb_cluster` instead. Removed in v1.0.0, the first release on or after August 20, 2027. To move an existing deployment without recreating it, see the [migration guide](" + MigratingGuideURL + ")."
	// WorkspaceDataSourceDeprecationMarkdown is the documentation form of WorkspaceDataSourceDeprecationMessage.
	WorkspaceDataSourceDeprecationMarkdown = "**Deprecated:** use `singlestoredb_cluster` or `singlestoredb_clusters` instead. Removed in v1.0.0, the first release on or after August 20, 2027. See the [migration guide](" + MigratingGuideURL + ")."
	// PrivateConnectionResourceDeprecationMessage is shown when singlestoredb_private_connection is used.
	// v1.0.0, the first release on or after April 30, 2027, removes the resource.
	PrivateConnectionResourceDeprecationMessage = "Use the singlestoredb_private_connection_v2 resource instead. This resource calls the v1 private connections API and is removed in v1.0.0, the first release on or after April 30, 2027."
	// PrivateConnectionDataSourceDeprecationMessage is shown when the singlestoredb_private_connection data source is used.
	PrivateConnectionDataSourceDeprecationMessage = "Use the singlestoredb_private_connection_v2 data source instead. This data source calls the v1 private connections API and is removed in v1.0.0, the first release on or after April 30, 2027."
	// PrivateConnectionsDataSourceDeprecationMessage is shown when singlestoredb_private_connections is used.
	PrivateConnectionsDataSourceDeprecationMessage = "Use the singlestoredb_private_connections_v2 data source instead. This data source calls the v1 private connections API and is removed in v1.0.0, the first release on or after April 30, 2027."
	// WorkspaceGroupConsistencyThreshold is the count of polling iterations where the state should equal the desired state.
	WorkspaceGroupConsistencyThreshold = 5
	// WorkspaceConsistencyThreshold is the count of polling iterations where the state should equal the desired state.
	WorkspaceConsistencyThreshold = 5
	// PrivateConnectionConsistencyThreshold is the count of polling iterations where the state should equal the desired state.
	PrivateConnectionConsistencyThreshold = 5
	// FlowInstanceCreationTimeout limits the Flow instance creation time.
	FlowInstanceCreationTimeout = time.Hour
	// FlowInstanceConsistencyThreshold is the count of polling iterations where the status should consistently be Running.
	FlowInstanceConsistencyThreshold = 5
	// AdminPasswordMinLength is the minimum length for the admin password.
	AdminPasswordMinLength = 14
	// TestIDValue indicates the value of the test only ID field.
	TestIDValue = "internal"
	// EnvTestAPIKey is the environmental variable for API key for integration tests.
	EnvTestAPIKey = "TEST_SINGLESTOREDB_API_KEY"
	// TestInitialWorkspaceGroupName is the default workspace group name in examples.
	TestInitialWorkspaceGroupName = "group"
	// TestInitialWorkspaceGroupExpiresAt is the initial workspace group expiration in examples.
	TestInitialWorkspaceGroupExpiresAt = "2222-01-01T00:00:00Z"
	// TestInitialAdminPassword is the initial workspace admin password in examples.
	TestInitialAdminPassword = "mockPassword193!"
	// TestInitialFirewallRange is the firewall range in the example.
	TestInitialFirewallRange = "0.0.0.0/0"
	// TestFirewallRangeAllTraffic is the firewall range in the example for allowing all traffic.
	TestFirewallFirewallRangeAllTraffic = "0.0.0.0/0"
	// TestInitialWorkspaceID is the workspace ID in the example.
	TestInitialWorkspaceID = "26171125-ecb8-5944-9896-209fbffc1f15"
	// TestInitialUpdateWindowDay is the default update window day in examples.
	TestInitialUpdateWindowDay = 6
	// TestInitialUpdateWindowHour is the default update window hour in examples.
	TestInitialUpdateWindowHour = 14
	// TestWorkspaceName is the default workspace name in examples.
	TestWorkspaceName = "workspace-1"
	// TestClusterName is the cluster name integration tests apply.
	// Leftover CI deployments are then identifiable, and they do not keep the example name workspace-1.
	TestClusterName = "terraform-cluster"
	// TestReaderWorkspaceName is the reader workspace name in the workspace_with_sql example.
	TestReaderWorkspaceName = "terraform-workspace-reader"
	// TestInitialWorkspaceSize is the default workspace size in examples.
	TestInitialWorkspaceSize = "S-00"
	// TestMaxIdleConns is the maximum number of idle connections for a SQL mysql connection for tests.
	TestMaxIdleConns = 16
	// TestMaxOpenConns is the maximum number of open connections for a SQL mysql connection for tests.
	TestMaxOpenConns = 64
	// TestWorkspaceGroupExpiration is the time after which an integration-test
	// workspace group or cluster auto-terminates. This cleans up resources when a
	// run does not reach destroy.
	TestWorkspaceGroupExpiration = 2 * time.Hour
	// ResourceTypeName is a type name for accessing resource objects in *.tf files. The other types are data source and provider.
	ResourceTypeName = "resource"
	// DataSourceTypeName is a type name for accessing data source objects in *.tf files. The other types are resource and provider.
	DataSourceTypeName = "data"
	// ProviderTypeName is a type name for accessing provider objects in *.tf files. The other types are resource and data source.
	ProviderTypeName = "provider"
	// TestInitialProjectName is the initial project name in the example.
	TestInitialProjectName = "Standard Project"
	// EnvSQLUserPassword is the env var for SQL user password / JWT on sql_execute and sql_query.
	EnvSQLUserPassword = "SINGLESTORE_SQL_USER_PASSWORD" //nolint:gosec
)

var (
	// APIKeyPathAttribute defines the API key path as a part of the provider configuration.
	APIKeyPathAttribute      = strings.Join([]string{APIKeyAttribute, "path"}, "_")
	InvalidAPIKeyErrorDetail = fmt.Sprintf("Ensure a valid API key is created at %s and it's provided in one of the following ways: \n1. Directly set as the '%s' attribute in the provider configuration.\n2. Stored in a file with its absolute path set in the '%s' attribute.\n3. Set as the '%s' environment variable.",
		PortalAPIKeysPageRedirect,
		APIKeyAttribute,
		APIKeyPathAttribute,
		EnvAPIKey,
	)
	CreditsErrorDetail                       = "Make sure your account has enough credits to perform this operation."
	AccessNotAuthorizedErrorDetail           = "The authenticated account is not authorized to perform this operation."
	ContactSupportErrorDetail                = fmt.Sprintf("Contact SingleStore support %s.", SupportURL)
	ContactSupportLaterErrorDetail           = fmt.Sprintf("If nothing changes in a few hours, contact SingleStore support %s.", SupportURL)
	CreateProviderIssueErrorDetail           = fmt.Sprintf("Internal error took place. Please, report the issue %s.", ProviderNewIssueURL)
	CreateProviderIssueIfNotClearErrorDetail = fmt.Sprintf("If the error is not clear, please report the issue %s.", SupportURL)
)
