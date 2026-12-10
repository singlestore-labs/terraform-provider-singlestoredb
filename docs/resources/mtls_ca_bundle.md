---
page_title: "singlestoredb_mtls_ca_bundle Resource - terraform-provider-singlestoredb"
subcategory: ""
description: |-
  Manage the CA bundle that a SingleStoreDB cluster uses to verify client certificates for mutual TLS (mTLS) connections. Clusters in a workspace group share one CA bundle. Declare this resource only once for the group, in one Terraform state, using any member cluster's ID. The provider does not enforce exclusive ownership. Changing any argument removes the bundle and uploads the new one, so mTLS connections that need it fail in between. This is not the SingleStore server CA bundle that clients use to verify the server.
---

# singlestoredb_mtls_ca_bundle (Resource)

Manage the CA bundle that a SingleStoreDB cluster uses to verify client certificates for mutual TLS (mTLS) connections. Clusters in a workspace group share one CA bundle. Declare this resource only once for the group, in one Terraform state, using any member cluster's ID. The provider does not enforce exclusive ownership. Changing any argument removes the bundle and uploads the new one, so mTLS connections that need it fail in between. This is not the SingleStore server CA bundle that clients use to verify the server.

## Example Usage

```terraform
provider "singlestoredb" {
  // The SingleStoreDB Terraform provider uses the SINGLESTOREDB_API_KEY environment variable for authentication.
  // Please set this environment variable with your SingleStore Management API key.
  // You can generate this key from the SingleStore Portal at https://portal.singlestore.com/organizations/org-id/api-keys.
}

variable "cluster_id" {
  description = "The ID of a cluster in the workspace group that verifies client certificates."
  type        = string
  default     = "01ede7ad-6e5e-43f2-80e6-f1139aebc47a"
}

// Declare this resource once for the group. Other clusters in the group use it automatically.
resource "singlestoredb_mtls_ca_bundle" "this" {
  cluster_id = var.cluster_id
  ca_bundle  = file("${path.module}/client-ca.pem") // The CA certificates that issued your client certificates.
}
```

### End-to-end mTLS

This example creates a cluster, a private CA, the CA bundle, a client certificate, and a database user that can log in only with that certificate.

```terraform
terraform {
  required_providers {
    singlestoredb = {
      source = "singlestore-labs/singlestoredb"
    }
    tls = {
      source = "hashicorp/tls"
    }
  }
}

provider "singlestoredb" {
  // The SingleStoreDB Terraform provider uses the SINGLESTOREDB_API_KEY environment variable for authentication.
  // Please set this environment variable with your SingleStore Management API key.
  // You can generate this key from the SingleStore Portal at https://portal.singlestore.com/organizations/org-id/api-keys.
}

resource "singlestoredb_cluster" "this" {
  name            = "mtls-cluster"
  project_name    = "Standard Project"
  size            = "S-00"
  firewall_ranges = ["0.0.0.0/0"] // Ensure restrictive ranges for production environments.
  expires_at      = "2222-01-01T00:00:00Z"
  cloud_provider  = "AWS"
  region_name     = "us-east-1"
}

// A private CA for client certificates. In production, use your organization's CA
// and load its certificate with file() instead.
resource "tls_private_key" "ca" {
  algorithm   = "ECDSA"
  ecdsa_curve = "P256"
}

resource "tls_self_signed_cert" "ca" {
  private_key_pem       = tls_private_key.ca.private_key_pem
  is_ca_certificate     = true
  validity_period_hours = 24 * 365
  allowed_uses          = ["cert_signing", "crl_signing"]

  subject {
    common_name = "Example client CA"
  }
}

// The cluster verifies client certificates against this bundle.
resource "singlestoredb_mtls_ca_bundle" "this" {
  cluster_id = singlestoredb_cluster.this.id
  ca_bundle  = tls_self_signed_cert.ca.cert_pem
}

// A client certificate signed by the CA.
resource "tls_private_key" "client" {
  algorithm   = "ECDSA"
  ecdsa_curve = "P256"
}

resource "tls_cert_request" "client" {
  private_key_pem = tls_private_key.client.private_key_pem

  subject {
    common_name = "app-client"
  }
}

resource "tls_locally_signed_cert" "client" {
  cert_request_pem      = tls_cert_request.client.cert_request_pem
  ca_private_key_pem    = tls_private_key.ca.private_key_pem
  ca_cert_pem           = tls_self_signed_cert.ca.cert_pem
  validity_period_hours = 24 * 30
  allowed_uses          = ["client_auth", "digital_signature"]
}

// A database user with no password. It can log in only with a client certificate for this subject.
resource "singlestoredb_sql_execute" "mtls_user" {
  depends_on = [singlestoredb_mtls_ca_bundle.this]

  endpoint = singlestoredb_cluster.this.endpoint
  username = "admin"
  password = singlestoredb_cluster.this.admin_password

  execute = "CREATE USER 'app'@'%' REQUIRE SUBJECT '/CN=app-client'"
  revert  = "DROP USER 'app'@'%'"
}

output "endpoint" {
  value = singlestoredb_cluster.this.endpoint
}

output "client_cert_pem" {
  value = tls_locally_signed_cert.client.cert_pem
}

output "client_key_pem" {
  value     = tls_private_key.client.private_key_pem
  sensitive = true
}
```

Log in as `app` with the client certificate and key:

```shell
terraform output -raw client_cert_pem > client.pem
(umask 077; rm -f client-key.pem; terraform output -raw client_key_pem > client-key.pem)
mysql -u app -h "$(terraform output -raw endpoint)" -P 3306 --ssl-cert=client.pem --ssl-key=client-key.pem -e 'select 1'
```

## Behavior

- **Declare the bundle once per workspace group.** If clusters A and B share a group, set `cluster_id` to A's ID. B uses the same bundle without a second resource. Do not declare or import it again in another module or Terraform state. The provider does not enforce exclusive ownership: concurrent uploads through A and B can both be accepted, and the last upload wins.
- **Changes replace the bundle.** The API has no update. Terraform removes the old bundle, waits until it is gone, and uploads the new one, so mTLS logins that need it fail in between. Edits that keep the same certificates (line endings, whitespace, comments) and other spellings of the same `cluster_id` UUID are not changes.
- **Uploads and removals are asynchronous.** Terraform waits up to 10 minutes for the uploaded bundle to be returned, and up to 5 minutes for a removed bundle to be gone; otherwise the apply fails with the last response. A failed upload (`ERROR`) is reported when the upload wait times out.
- **Uploads that may have landed.** If the upload wait times out or stops early (for example, it is canceled or gets 401), or the upload request fails in a way that does not rule out that it was accepted (a server error, rate limiting, or a network error after the HTTP client's retries), Terraform saves the resource as tainted. The next apply removes the bundle if it landed and uploads it again, and destroy removes it. Until 10 minutes after the upload, the API returns no bundle while one may still be landing, so refresh keeps the resource, and the next apply or destroy waits for the rest of that time before concluding that nothing landed. If it cannot tell, it fails and keeps the resource. A rejected upload (for example, 400) saves nothing.
- **Drift.** A bundle removed outside Terraform, or one whose last upload failed, is removed from state and uploaded on the next apply.
- **Terraform never removes a bundle it did not upload.** If a different bundle is in place, refresh removes the resource from state and leaves that bundle, and the next apply fails and says to import it. If a different bundle is uploaded after the refresh (for example, with `-refresh=false`), destroy and replacement leave it, warn, and remove the resource from state. The HTTP client retries a failed removal request, so a bundle uploaded during that retry can still be removed.
- **Import.** Import with the cluster ID set in `cluster_id`, and set `ca_bundle` to the installed certificates first; otherwise the next plan replaces the bundle. A group whose last upload failed has no bundle to import.
- **Deleting the cluster in `cluster_id`.** Terraform tracks the bundle through that cluster. If it is deleted while other clusters in the group remain, the resource is removed from state although the group keeps its bundle, and creating it again fails because a bundle exists. Point `cluster_id` at a remaining cluster in the group and import the bundle.

<!-- schema generated by tfplugindocs -->
## Schema

### Required

- `ca_bundle` (String) The PEM-encoded CA certificates used to verify client certificates for mTLS connections. It must start with `-----BEGIN CERTIFICATE-----` and contain only certificates. Changes to line endings, whitespace, or comments are not changes. To load it from a file, use `file("${path.module}/ca.pem")`.
- `cluster_id` (String) The ID of a cluster in the workspace group. The bundle applies to every cluster in that group.

### Read-Only

- `id` (String) The resource ID. The CA bundle has no ID of its own, so this is `cluster_id` in canonical UUID form. Use it to import the resource.

## Import

Import is supported using the following syntax:

In Terraform v1.5.0 and later, the [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used with the `id` attribute, for example:

```terraform
import {
  to = singlestoredb_mtls_ca_bundle.this
  id = "01ede7ad-6e5e-43f2-80e6-f1139aebc47a"
}
```

The [`terraform import` command](https://developer.hashicorp.com/terraform/cli/commands/import) can be used, for example:

```shell
terraform import singlestoredb_mtls_ca_bundle.this 01ede7ad-6e5e-43f2-80e6-f1139aebc47a
```
