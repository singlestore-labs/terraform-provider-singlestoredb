package regionsv2_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/examples"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/config"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/testutil"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

const regionCmekInfoAddress = "data.singlestoredb_region_cmek_info.this"

// regionCmekInfoConfig points the published example at the given provider and
// region, so tests also catch drift between the example and the schema.
func regionCmekInfoConfig(cloudProvider, regionName string) string {
	return testutil.UpdatableConfig(examples.RegionCmekInfoDataSource).
		WithRegionCmekInfoDataSource("this")("cloud_provider", cty.StringVal(cloudProvider)).
		WithRegionCmekInfoDataSource("this")("region_name", cty.StringVal(regionName)).
		String()
}

// serveCmekInfo answers every request with info as JSON.
func serveCmekInfo(t *testing.T, info management.CMEKInfo) string {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Content-Type", "application/json")
		_, err := w.Write(testutil.MustJSON(info))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	return server.URL
}

func expectRegionCmekInfoError(t *testing.T, serverURL, cloudProvider, regionName string, expected *regexp.Regexp) {
	t.Helper()

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: serverURL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config:      regionCmekInfoConfig(cloudProvider, regionName),
				ExpectError: expected,
			},
		},
	})
}

func TestReadsRegionCmekInfoAWS(t *testing.T) {
	info := management.CMEKInfo{
		Provider: management.CloudProviderAWS,
		Region:   "us-east-1",
		Aws: &management.CMEKInfoAWS{
			AccountIDs: []string{"111122223333", "444455556666"},
			KeyPolicyStatement: management.AWSKeyPolicyStatement{
				Sid:      "AllowSingleStoreCMEK",
				Effect:   "Allow",
				Action:   []string{"kms:Decrypt", "kms:Encrypt", "kms:GenerateDataKey*"},
				Resource: "*",
				Principal: management.AWSKeyPolicyStatementPrincipal{
					AWS: []string{
						"arn:aws:iam::111122223333:root",
						"arn:aws:iam::444455556666:root",
					},
				},
			},
		},
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/v2/regions/cmekInfo", r.URL.Path)
		require.Equal(t, "AWS", r.URL.Query().Get("provider"))
		require.Equal(t, "us-east-1", r.URL.Query().Get("region"))
		w.Header().Add("Content-Type", "application/json")
		_, err := w.Write(testutil.MustJSON(info))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.RegionCmekInfoDataSource,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(regionCmekInfoAddress, config.IDAttribute, "AWS/us-east-1"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "cloud_provider", "AWS"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "region_name", "us-east-1"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.account_ids.#", "2"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.account_ids.0", "111122223333"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.account_ids.1", "444455556666"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.key_policy_statement.sid", "AllowSingleStoreCMEK"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.key_policy_statement.effect", "Allow"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.key_policy_statement.resource", "*"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.key_policy_statement.action.#", "3"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.key_policy_statement.action.0", "kms:Decrypt"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.key_policy_statement.principal.aws.#", "2"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.key_policy_statement.principal.aws.0", "arn:aws:iam::111122223333:root"),
					resource.TestCheckNoResourceAttr(regionCmekInfoAddress, "azure"),
					resource.TestCheckNoResourceAttr(regionCmekInfoAddress, "gcp"),
				),
			},
		},
	})
}

func TestReadsRegionCmekInfoAzure(t *testing.T) {
	info := management.CMEKInfo{
		Provider: management.CloudProviderAzure,
		Region:   "eastus",
		Azure: &management.CMEKInfoAzure{
			AppClientIDs: []string{"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"},
			RequiredRole: "Key Vault Crypto User",
		},
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/v2/regions/cmekInfo", r.URL.Path)
		require.Equal(t, "Azure", r.URL.Query().Get("provider"))
		require.Equal(t, "eastus", r.URL.Query().Get("region"))
		w.Header().Add("Content-Type", "application/json")
		_, err := w.Write(testutil.MustJSON(info))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: regionCmekInfoConfig("Azure", "eastus"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(regionCmekInfoAddress, config.IDAttribute, "Azure/eastus"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "cloud_provider", "Azure"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "region_name", "eastus"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "azure.app_client_ids.#", "1"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "azure.app_client_ids.0", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "azure.required_role", "Key Vault Crypto User"),
					resource.TestCheckNoResourceAttr(regionCmekInfoAddress, "aws"),
					resource.TestCheckNoResourceAttr(regionCmekInfoAddress, "gcp"),
				),
			},
		},
	})
}

func TestReadsRegionCmekInfoGCP(t *testing.T) {
	info := management.CMEKInfo{
		Provider: management.CloudProviderGCP,
		Region:   "us-central1",
		Gcp: &management.CMEKInfoGCP{
			ManagerServiceAccount: "manager@singlestore-project.iam.gserviceaccount.com",
			ManagerPermissions:    []string{"cloudkms.cryptoKeys.get", "cloudkms.cryptoKeys.getIamPolicy"},
			ServiceAgents:         []string{"service-123456@gs-project-accounts.iam.gserviceaccount.com"},
			ServiceAgentRole:      "roles/cloudkms.cryptoKeyEncrypterDecrypter",
		},
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/v2/regions/cmekInfo", r.URL.Path)
		require.Equal(t, "GCP", r.URL.Query().Get("provider"))
		require.Equal(t, "us-central1", r.URL.Query().Get("region"))
		w.Header().Add("Content-Type", "application/json")
		_, err := w.Write(testutil.MustJSON(info))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: regionCmekInfoConfig("GCP", "us-central1"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(regionCmekInfoAddress, config.IDAttribute, "GCP/us-central1"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "cloud_provider", "GCP"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "region_name", "us-central1"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "gcp.manager_service_account", "manager@singlestore-project.iam.gserviceaccount.com"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "gcp.manager_permissions.#", "2"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "gcp.manager_permissions.0", "cloudkms.cryptoKeys.get"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "gcp.service_agents.#", "1"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "gcp.service_agents.0", "service-123456@gs-project-accounts.iam.gserviceaccount.com"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "gcp.service_agent_role", "roles/cloudkms.cryptoKeyEncrypterDecrypter"),
					resource.TestCheckNoResourceAttr(regionCmekInfoAddress, "aws"),
					resource.TestCheckNoResourceAttr(regionCmekInfoAddress, "azure"),
				),
			},
		},
	})
}

func TestRegionCmekInfoNotFoundIncludesAPIReason(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, err := w.Write([]byte("CMEK is not supported in region us-east-7"))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	expectRegionCmekInfoError(t, server.URL, "AWS", "us-east-7",
		regexp.MustCompile(`(?s)Region CMEK info not found.*CMEK is not supported in region\s+us-east-7`))
}

func TestRegionCmekInfoMissingRequestedBlock(t *testing.T) {
	serverURL := serveCmekInfo(t, management.CMEKInfo{
		Provider: management.CloudProviderAWS,
		Region:   "us-east-1",
	})

	expectRegionCmekInfoError(t, serverURL, "AWS", "us-east-1",
		regexp.MustCompile(`returned no AWS key setup information`))
}

func TestRegionCmekInfoOnlyOtherProviderBlock(t *testing.T) {
	serverURL := serveCmekInfo(t, management.CMEKInfo{
		Provider: management.CloudProviderAzure,
		Region:   "eastus",
		Gcp: &management.CMEKInfoGCP{
			ManagerServiceAccount: "manager@singlestore-project.iam.gserviceaccount.com",
		},
	})

	expectRegionCmekInfoError(t, serverURL, "Azure", "eastus",
		regexp.MustCompile(`returned no Azure key setup information`))
}

func TestRegionCmekInfoWrongProvider(t *testing.T) {
	serverURL := serveCmekInfo(t, management.CMEKInfo{
		Provider: management.CloudProviderGCP,
		Region:   "us-central1",
		Gcp: &management.CMEKInfoGCP{
			ManagerServiceAccount: "manager@singlestore-project.iam.gserviceaccount.com",
		},
	})

	expectRegionCmekInfoError(t, serverURL, "AWS", "us-east-1",
		regexp.MustCompile(`(?s)returned CMEK information for cloud provider\s+"GCP"\s+when\s+"AWS"\s+was\s+requested`))
}

func TestRegionCmekInfoNonJSONResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Content-Type", "text/html")
		_, err := w.Write([]byte("<html>maintenance</html>"))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	expectRegionCmekInfoError(t, server.URL, "AWS", "us-east-1",
		regexp.MustCompile(`returned no CMEK information`))
}

// Blocks for other providers must not be stored even if the API returns them
// alongside the requested one.
func TestRegionCmekInfoIgnoresOtherProviderBlocks(t *testing.T) {
	serverURL := serveCmekInfo(t, management.CMEKInfo{
		Provider: management.CloudProviderAWS,
		Region:   "us-east-1",
		Aws: &management.CMEKInfoAWS{
			AccountIDs: []string{"111122223333"},
			KeyPolicyStatement: management.AWSKeyPolicyStatement{
				Sid:    "AllowSingleStoreCMEK",
				Effect: "Allow",
			},
		},
		Azure: &management.CMEKInfoAzure{
			AppClientIDs: []string{"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"},
			RequiredRole: "Key Vault Crypto User",
		},
		Gcp: &management.CMEKInfoGCP{
			ManagerServiceAccount: "manager@singlestore-project.iam.gserviceaccount.com",
		},
	})

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: serverURL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.RegionCmekInfoDataSource,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.account_ids.#", "1"),
					resource.TestCheckNoResourceAttr(regionCmekInfoAddress, "azure"),
					resource.TestCheckNoResourceAttr(regionCmekInfoAddress, "gcp"),
				),
			},
		},
	})
}

// Blank or padded region names are rejected at plan time, before any API call.
func TestRegionCmekInfoRejectsBlankRegionName(t *testing.T) {
	for _, region := range []string{"", "   ", " us-east-1", "us-east-1 "} {
		t.Run(region, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				require.Fail(t, "should not call API with invalid region_name")
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(server.Close)

			testutil.UnitTest(t, testutil.UnitTestConfig{
				APIServiceURL: server.URL,
				APIKey:        testutil.UnusedAPIKey,
			}, resource.TestCase{
				Steps: []resource.TestStep{
					{
						Config:      regionCmekInfoConfig("AWS", region),
						ExpectError: regexp.MustCompile(`must not be blank or have leading or trailing\s+whitespace`),
					},
				},
			})
		})
	}
}

// Lists the API omits are stored as empty, not null, so references such as
// length() keep working.
func TestRegionCmekInfoOmittedListsAreEmpty(t *testing.T) {
	serverURL := serveCmekInfo(t, management.CMEKInfo{
		Provider: management.CloudProviderAWS,
		Region:   "us-east-1",
		Aws: &management.CMEKInfoAWS{
			KeyPolicyStatement: management.AWSKeyPolicyStatement{
				Sid:    "AllowSingleStoreCMEK",
				Effect: "Allow",
			},
		},
	})

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: serverURL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.RegionCmekInfoDataSource,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.account_ids.#", "0"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.key_policy_statement.action.#", "0"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "aws.key_policy_statement.principal.aws.#", "0"),
				),
			},
		},
	})
}

func TestRegionCmekInfoUnauthorized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        "invalid",
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config:      regionCmekInfoConfig("AWS", "us-east-1"),
				ExpectError: regexp.MustCompile(http.StatusText(http.StatusUnauthorized)),
			},
		},
	})
}

func TestRegionCmekInfoInvalidProvider(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		require.Fail(t, "should not call API with invalid cloud_provider")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)

	testutil.UnitTest(t, testutil.UnitTestConfig{
		APIServiceURL: server.URL,
		APIKey:        testutil.UnusedAPIKey,
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config:      regionCmekInfoConfig("InvalidCloud", "us-east-1"),
				ExpectError: regexp.MustCompile(`Attribute cloud_provider value must be one of`),
			},
		},
	})
}

func TestReadsRegionCmekInfoIntegration(t *testing.T) {
	testutil.IntegrationTest(t, testutil.IntegrationTestConfig{
		APIKey: os.Getenv(config.EnvTestAPIKey),
	}, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: examples.RegionCmekInfoDataSource,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(regionCmekInfoAddress, config.IDAttribute, "AWS/us-east-1"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "cloud_provider", "AWS"),
					resource.TestCheckResourceAttr(regionCmekInfoAddress, "region_name", "us-east-1"),
					resource.TestCheckResourceAttrSet(regionCmekInfoAddress, "aws.account_ids.0"),
					resource.TestCheckResourceAttrSet(regionCmekInfoAddress, "aws.key_policy_statement.effect"),
				),
			},
		},
	})
}
