provider "singlestoredb" {
  // The SingleStoreDB Terraform provider uses the SINGLESTOREDB_API_KEY environment variable for authentication.
  // Please set this environment variable with your SingleStore Management API key.
  // You can generate this key from the SingleStore Portal at https://portal.singlestore.com/organizations/org-id/api-keys.
}

resource "singlestoredb_delegated_entity" "this" {
  cluster_id = "aabbccdd-eeff-1234-5678-90abcdef1234"
  entity     = "arn:aws:iam::123456789012:role/singlestore-s3-ro"
}

output "delegated_entity_created_at" {
  value = singlestoredb_delegated_entity.this.created_at
}
