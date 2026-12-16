provider "singlestoredb" {
  // The SingleStoreDB Terraform provider uses the SINGLESTOREDB_API_KEY environment variable for authentication.
  // Please set this environment variable with your SingleStore Management API key.
  // You can generate this key from the SingleStore Portal at https://portal.singlestore.com/organizations/org-id/api-keys.
}

data "singlestoredb_cluster_identity" "this" {
  cluster_id = "aabbccdd-eeff-1234-5678-90abcdef1234" # Replace with the actual ID of the cluster.
}

output "cluster_identity" {
  value = data.singlestoredb_cluster_identity.this.identity
}
