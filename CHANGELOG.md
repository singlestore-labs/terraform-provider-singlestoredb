# Changelog

## Unreleased

### Deprecated

- `singlestoredb_private_connection` and its data sources are deprecated and are removed in v1.0.0, the first release on or after April 30, 2027. Use `singlestoredb_private_connection_v2` and `singlestoredb_private_connections_v2`, which call the v2 private connections API.

### Added

- `singlestoredb_private_connection_v2` resource and the `singlestoredb_private_connection_v2` and `singlestoredb_private_connections_v2` data sources. A private connection targets a cluster through the v2 Management API. `cluster_id`, `type`, `service_name`, `kai_endpoint_id`, and the ports replace the connection. `allow_list` and `supported_cross_regions` can be updated.

### Changed

- `singlestoredb_private_connection` targets a cluster. When only the deprecated `workspace_group_id` is set, the group must contain exactly one active workspace, which is used as the cluster; otherwise create fails and asks for `cluster_id`. Previously, a `workspace_group_id`-only configuration created a workspace group level connection.

### Fixed

- `singlestoredb_private_connection`: a `cluster_id` or `workspace_id` in uppercase no longer fails after create with an inconsistent result, and the two aliases are compared as UUIDs. A create whose response is lost or answered with a conflict reports that a connection may exist and how to import it. A connection whose wait fails after create is kept in state instead of being duplicated by the next apply, and a `DELETED` status without an error message no longer crashes the provider.

## v0.2.1 - 2026-12-21

### Added

- `singlestoredb_mtls_ca_bundle` resource. It manages the CA bundle a cluster uses to verify client certificates for mutual TLS (mTLS) connections; clusters in a workspace group share one bundle. Plans reject bundles that are not PEM certificates, including bundles with a private key. Changes replace the bundle, and import is by cluster ID (#160).
- `singlestoredb_cluster_identity` data source for reading a cluster's cloud workload identity ARN (#161).
- `singlestoredb_delegated_entity` resource for managing individual delegated entities on a cluster's workspace group (#161).
- `singlestoredb_cluster.cmek_id` sets the customer-managed encryption key (CMEK) that encrypts the cluster disk volumes and its data bucket. It can be set only on create. `singlestoredb_cluster` and `singlestoredb_clusters` data sources report it (#163).
- `singlestoredb_region_cmek_info` data source for retrieving the SingleStore identities required to authorize a customer-managed encryption key (CMEK) in a cloud provider region (#170).

### Fixed

- `singlestoredb_workspace_group`: wait for the workspace group to leave `PENDING` before sending `PATCH` on update, avoiding HTTP 500 errors when updating right after creation or during an update window (#162).

### Dependencies

- Bump `github.com/singlestore-labs/singlestore-go/management` from 1.2.178-dev to 1.2.187-dev (#165).

## v0.2.0 - 2026-11-19

### Deprecated

- `singlestoredb_regions` is deprecated and is removed in v1.0.0, the first release on or after August 20, 2027. Use the `singlestoredb_regions_v2` data source instead, and set `cloud_provider` and `region_name` on `singlestoredb_workspace_group` instead of `region_id` (#146).
- `singlestoredb_workspace` and `singlestoredb_workspace_group` are deprecated. They keep their current behavior in v0.2.0. Plans print a deprecation warning. The resources are removed in v1.0.0, the first release on or after August 20, 2027. The move onto `singlestoredb_cluster` is documented in `MIGRATING.md` (#154).
- `singlestoredb_workspace`, `singlestoredb_workspaces`, `singlestoredb_workspace_group`, and `singlestoredb_workspace_groups` data sources are deprecated. They keep their current behavior in v0.2.0. Plans print a deprecation warning. The data sources are removed in v1.0.0, the first release on or after August 20, 2027. Use `singlestoredb_cluster` and `singlestoredb_clusters`. The move is documented in `MIGRATING.md` (#154).

### Added

- `singlestoredb_cluster` resource. Use the cluster resource for new deployments (#152).
- `singlestoredb_cluster` and `singlestoredb_clusters` data sources (#153).

### Changed

The list of changes below reflects the differences in behavior between singlestoredb_cluster and singlestoredb_workspace/singlestoredb_workspace_group.
- `singlestoredb_cluster.admin_password` is read-only. Management API generates the password and returns it only on create. Terraform stores that value, and refresh keeps it. Setting a password is unavailable and may be added in a later release (#152).
- `singlestoredb_cluster` requires `cloud_provider` and `region_name`. `expires_at` can be set only on create; equivalent RFC3339 spellings of the current expiration are not a change. `update_window` is read-only until `POST` and `PATCH /v2/clusters` apply those fields (#152).
- Omitting `singlestoredb_cluster.suspended` leaves the current status unchanged, so a cluster suspended by `auto_suspend` is not resumed. On create it must be `false` or omitted. `singlestoredb_workspace.suspended` defaults to `false`, so an omitted value resumes a workspace that `auto_suspend` suspended. Neither resource can change `suspended` and other configuration in the same apply, or change other configuration while suspended (#152).
- `singlestoredb_cluster` explains that `PENDING` can also mean the cluster is offline or impacted. Management API reports those states as `PENDING`, so updates wait until the cluster is `ACTIVE` or `SUSPENDED`; destroy does not wait (#152).
- `singlestoredb_cluster.auto_suspend.suspend_after_seconds` is an integer number of seconds. The Management API stores idle and scheduled delays as integers (#152).

### Fixed

- Management API errors mention an invalid API key only for HTTP 401. HTTP 403 responses mention credits only when the body indicates a billing or plan problem, and explain that the account is not authorized when the body reports that access is denied (for example, "Access to organization is not authorized") (#135).

### Build

- Upgrade Go version to 1.26.11 (#140, #156).

### Dependencies

- Bump `github.com/stretchr/testify` from 1.8.4 to 1.11.1 (#132).
- Bump `google.golang.org/grpc` from 1.82.1 to 1.83.2 (#133, #134).
- Bump `golang.org/x/crypto` from 0.52.0 to 0.58.1-0.20261009181718-2f1f834330b2 (#134, #140, #156).
- Bump `golang.org/x/net` from 0.55.0 to 0.62.0 (#134, #140, #156).

## v0.1.19 - 2026-07-31

### Fixed

- Fixed "Provider produced inconsistent result after apply" errors on `singlestoredb_workspace_group.firewall_ranges` when the Management API returns ranges in a different order, reports unrestricted access via `allowAllTraffic`, or has not yet applied a firewall update. Updates now wait for the reported allowlist to converge, and Terraform state keeps the configured order when the API reports an equivalent set (#130).

### Added

- New `singlestoredb_sql_execute` resource for DDL/DML against Helios workspaces via the Data API, with optional read-back for drift detection (#118).
- New `singlestoredb_sql_query` data source for read-only SQL queries at plan/apply time (#118).
- `SINGLESTORE_SQL_USER_PASSWORD` environment variable for SQL user password / JWT fallback on SQL resources and data sources (#118).

### Changed

- Rewrote `singlestoredb_workspace_with_sql` example to use `singlestoredb_sql_execute` resources instead of `null_resource` and the `mysql` CLI (#118).

### Dependencies

- Bump `google.golang.org/grpc` from 1.79.3 to 1.82.1 (#129).
- Bump `golang.org/x/crypto` from 0.51.0 to 0.52.0 (#127).
- Bump `golang.org/x/net` from 0.48.0 to 0.55.0 (#123).

## v0.1.18 - 2026-07-02

### Fixed

- Fixed a panic (nil pointer dereference) when updating a `singlestoredb_private_connection` and the Management API returned a private connection with a null `allow_list` while waiting for the update to converge (#121).

## v0.1.17 - 2026-07-01

### Fixed

- Fixed a bug where Flow instances would report erroneous data in the plan (#112).
- Fixed a bug where Flow instances would report as ready when they were not (#112).

### Changed

- Updated 403 response to mention credits where applicable (#117).

## v0.1.16 - 2026-05-18

### Fixed

- Fixed a bug where workspace group update resulted in empty password being sent in a patch request, so users were getting the error "password must contain at least 14 characters" (#108).

## v0.1.15 - 2026-04-28

### Added

- New `singlestoredb_project` resource with generated documentation (#100, #102).
- New `singlestoredb_roles` resource and data source (#98).

### Changed

- `singlestoredb_team`: `member_users` and `member_teams` are now sets of strings instead of lists. This removes order-sensitive plan diffs when the backend returns members in a different order than configured. Existing state from prior provider versions is read transparently; no manual migration is required (#101).

### Build

- Upgrade Go version to 1.25 (#103).

### Dependencies

- Bump `google.golang.org/grpc` from 1.67.1 to 1.79.3 (#95).
- Bump `github.com/cloudflare/circl` from 1.6.1 to 1.6.3 (#88).

## v0.1.14 - 2026-03-31

### Added

- Allow assigning a project to a cluster (#94).

### Changed

- Pin releaser version (#99).

## v0.1.11 - 2026-03-23

### Added

- Autoscale on workspace creation.

### Fixed

- `singlestoredb_flow`: add validation for `user_name` and `database_name` fields (#97).

### Tests

- Fix `testGrantRevokeUserRole(s)Integration` (#87).

## v0.1.10 - 2026-03-06

### Added

- `update_window` field on `singlestoredb_workspace_group` for create/update (#86).

### Fixed

- Miscellaneous fixes for parsing and documentation (#93).

### Tests

- Use unique team names in tests (#81).

## v0.1.9 - 2026-02-16

### Added

- Support for Flow instances (#84).
- `make format` command (#85).

### Dependencies

- Bump `singlestore-go` to 1.2.144 (#79).
- Bump `github.com/cloudflare/circl` from 1.3.7 to 1.6.1 (#82).
- Bump `golang.org/x/net` from 0.28.0 to 0.38.0 (#59).

## v0.1.8 - 2025-12-12

### Changed

- Clean up resources on not-found responses (#78).

## v0.1.7 - 2025-12-04

### Added

- Configurable client timeout (#77).

## v0.1.6 - 2025-11-03

### Added

- Look up workspaces by name (#76).
- Look up workspace groups by name (#75).

## v0.1.5 - 2025-10-15

### Added

- Documentation for importing private connections (#73).
- Documentation for importing users and teams (#74).
- SQL documentation (#72).

## v0.1.4 - 2025-08-27

### Fixed

- Azure region case mismatch (#71).

## v0.1.3 - 2025-08-08

### Added

- Import documentation (#70).

## v0.1.2 - 2025-08-01

### Added

- Look up teams by name (#69).
- Release and GPG documentation (#68).

## v0.1.1 - 2025-07-08

Re-tag of `v0.1.0` — no code changes.
