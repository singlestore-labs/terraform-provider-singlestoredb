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
