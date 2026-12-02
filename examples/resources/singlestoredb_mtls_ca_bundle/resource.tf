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

// Clusters in the same workspace group share one CA bundle; manage it with one resource per group.
resource "singlestoredb_mtls_ca_bundle" "this" {
  cluster_id = var.cluster_id
  ca_bundle  = file("${path.module}/client-ca.pem") // The CA certificates that issued your client certificates.
}

output "state" {
  value = singlestoredb_mtls_ca_bundle.this.state
}
