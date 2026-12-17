provider "singlestoredb" {
  // The SingleStoreDB Terraform provider uses the SINGLESTOREDB_API_KEY environment variable for authentication.
  // Please set this environment variable with your SingleStore Management API key.
  // You can generate this key from the SingleStore Portal at https://portal.singlestore.com/organizations/org-id/api-keys.
}

data "singlestoredb_region_cmek_info" "this" {
  cloud_provider = "AWS"
  region_name    = "us-east-1"
}

output "region_cmek_info" {
  value = data.singlestoredb_region_cmek_info.this
}
