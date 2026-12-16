package provider

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	tsClient "github.com/timescale/terraform-provider-timescale/internal/client"
)

func TestServiceResource_Default_Success(t *testing.T) {
	// Test resource creation succeeds
	config := &ServiceConfig{
		Name:         testServiceName("default"),
		ResourceName: "resource",
	}
	renamed := testServiceName("default-renamed")
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			// Create default and Read testing
			{
				Config: getServiceConfig(t, config),
				Check: resource.ComposeAggregateTestCheckFunc(
					// Verify the name is set.
					resource.TestCheckResourceAttrSet("timescale_service.resource", "name"),
					// Verify ID value is set in state.
					resource.TestCheckResourceAttrSet("timescale_service.resource", "id"),
					resource.TestCheckResourceAttrSet("timescale_service.resource", "password"),
					resource.TestCheckResourceAttrSet("timescale_service.resource", "hostname"),
					resource.TestCheckResourceAttrSet("timescale_service.resource", "username"),
					resource.TestCheckResourceAttrSet("timescale_service.resource", "port"),
					resource.TestCheckResourceAttr("timescale_service.resource", "milli_cpu", "500"),
					resource.TestCheckResourceAttr("timescale_service.resource", "memory_gb", "2"),
					resource.TestCheckResourceAttr("timescale_service.resource", "region_code", "us-east-1"),
					resource.TestCheckResourceAttr("timescale_service.resource", "platform", "STANDARD"),
					resource.TestCheckResourceAttr("timescale_service.resource", "ha_replicas", "0"),
					resource.TestCheckResourceAttr("timescale_service.resource", "sync_replicas", "0"),
					resource.TestCheckResourceAttr("timescale_service.resource", "connection_pooler_enabled", "false"),
					resource.TestCheckResourceAttr("timescale_service.resource", "data_tiering_enabled", "false"),
					resource.TestCheckResourceAttr("timescale_service.resource", "environment_tag", "DEV"),
					resource.TestCheckNoResourceAttr("timescale_service.resource", "vpc_id"),
				),
			},
			// Set one reload parameter and one restart parameter
			{
				Config: getServiceConfig(t, config.WithPostgresParameters(map[string]string{
					"work_mem":        "16MB",
					"max_connections": "150",
				})),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.resource", "postgres_parameters.%", "2"),
					resource.TestCheckResourceAttr("timescale_service.resource", "postgres_parameters.work_mem", "16MB"),
					resource.TestCheckResourceAttr("timescale_service.resource", "postgres_parameters.max_connections", "150"),
					testAccCheckLiveParameter(t, "timescale_service.resource", "work_mem", "16MB"),
					testAccCheckLiveParameter(t, "timescale_service.resource", "max_connections", "150"),
				),
			},
			// Change a value
			{
				Config: getServiceConfig(t, config.WithPostgresParameters(map[string]string{
					"work_mem":        "32MB",
					"max_connections": "150",
				})),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.resource", "postgres_parameters.work_mem", "32MB"),
					testAccCheckLiveParameter(t, "timescale_service.resource", "work_mem", "32MB"),
				),
			},
			// Remove a key: state forgets it, the service keeps the value
			{
				Config: getServiceConfig(t, config.WithPostgresParameters(map[string]string{
					"work_mem": "32MB",
				})),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.resource", "postgres_parameters.%", "1"),
					resource.TestCheckNoResourceAttr("timescale_service.resource", "postgres_parameters.max_connections"),
					testAccCheckLiveParameter(t, "timescale_service.resource", "max_connections", "150"),
				),
			},
			// Do a compute resize
			{
				Config: getServiceConfig(t, config.WithSpec(1000, 4)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.resource", "milli_cpu", "1000"),
					resource.TestCheckResourceAttr("timescale_service.resource", "memory_gb", "4"),
					resource.TestCheckResourceAttr("timescale_service.resource", "postgres_parameters.work_mem", "32MB"),
					testAccCheckLiveParameter(t, "timescale_service.resource", "work_mem", "32MB"),
				),
			},
			// Update service name
			{
				Config: getServiceConfig(t, config.WithName(renamed)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.resource", "name", renamed),
				),
			},
			// Update tag
			{
				Config: getServiceConfig(t, config.WithEnvironment("PROD")),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.resource", "environment_tag", "PROD"),
				),
			},
			// Enable pooler
			{
				Config: getServiceConfig(t, config.WithPooler(true)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.resource", "connection_pooler_enabled", "true"),
					resource.TestCheckResourceAttrSet("timescale_service.resource", "pooler_hostname"),
					resource.TestCheckResourceAttrSet("timescale_service.resource", "pooler_port"),
				),
			},
			// Enable data tiering (requires Scale or Enterprise plan on the test project).
			// Disabling is intentionally not tested: the API does not support it
			{
				Config: getServiceConfig(t, config.WithDataTiering(true)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.resource", "data_tiering_enabled", "true"),
				),
			},
			// Enable HA replica (deprecated but still maintained for backwards compatibility)
			{
				Config: getServiceConfig(t, config.WithEnableHAReplica(true).WithHAReplicasCount(1)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.resource", "enable_ha_replica", "true"),
					resource.TestCheckResourceAttr("timescale_service.resource", "ha_replicas", "1"),
					resource.TestCheckResourceAttrSet("timescale_service.resource", "replica_hostname"),
					resource.TestCheckResourceAttrSet("timescale_service.resource", "replica_port"),
				),
			},
			// Enable 1 replicas (1 async)
			{
				Config: getServiceConfig(t, config.WithHAReplicasAndSync(1, 0)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.resource", "ha_replicas", "1"),
					resource.TestCheckResourceAttr("timescale_service.resource", "sync_replicas", "0"),
				),
			},
			// Enable 2 replicas (2 async)
			{
				Config: getServiceConfig(t, config.WithHAReplicasAndSync(2, 0)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.resource", "ha_replicas", "2"),
					resource.TestCheckResourceAttr("timescale_service.resource", "sync_replicas", "0"),
				),
			},
			// Enable 2 replicas with 1 sync (1 sync + 1 async)
			{
				Config: getServiceConfig(t, config.WithHAReplicasAndSync(2, 1)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.resource", "ha_replicas", "2"),
					resource.TestCheckResourceAttr("timescale_service.resource", "sync_replicas", "1"),
				),
			},
		},
	})
}

func TestServiceResource_Read_Replica(t *testing.T) {
	t.Skipf("skip until fix")
	const (
		primaryName = "primary"
		extraName   = "extra"
		replicaName = "read_replica"
		primaryFQID = "timescale_service." + primaryName
		extraFQID   = "timescale_service." + extraName
		replicaFQID = "timescale_service." + replicaName
	)
	var (
		primaryServiceName = testServiceName("replica-source")
		replicaRenamed     = testServiceName("replica-renamed")
		primaryConfig      = &ServiceConfig{
			ResourceName: primaryName,
			Name:         primaryServiceName,
		}
		extraConfig = &ServiceConfig{
			ResourceName: extraName,
			Name:         testServiceName("replica-extra"),
		}
		replicaConfig = &ServiceConfig{
			ResourceName:      replicaName,
			ReadReplicaSource: primaryFQID + ".id",
			MilliCPU:          500,
			MemoryGB:          2,
		}
		extraReplicaConfig = &ServiceConfig{
			ResourceName:      replicaName + "_2",
			ReadReplicaSource: primaryFQID + ".id",
		}
	)
	// Test creating a service with a read replica
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			{
				Config: getServiceConfig(t, primaryConfig, replicaConfig),
				Check: resource.ComposeAggregateTestCheckFunc(
					// Verify service attributes
					resource.TestCheckResourceAttr(primaryFQID, "name", primaryServiceName),
					resource.TestCheckResourceAttrSet(primaryFQID, "id"),
					resource.TestCheckResourceAttrSet(primaryFQID, "password"),
					resource.TestCheckResourceAttrSet(primaryFQID, "hostname"),
					resource.TestCheckResourceAttrSet(primaryFQID, "username"),
					resource.TestCheckResourceAttrSet(primaryFQID, "port"),
					resource.TestCheckResourceAttr(primaryFQID, "milli_cpu", "500"),
					resource.TestCheckResourceAttr(primaryFQID, "memory_gb", "2"),
					resource.TestCheckResourceAttr(primaryFQID, "region_code", "us-east-1"),
					resource.TestCheckResourceAttr(primaryFQID, "ha_replicas", "0"),
					resource.TestCheckResourceAttr(primaryFQID, "sync_replicas", "0"),
					resource.TestCheckNoResourceAttr(primaryFQID, "vpc_id"),

					// Verify read replica attributes
					resource.TestCheckResourceAttr(replicaFQID, "name", "replica-"+primaryServiceName),
					resource.TestCheckResourceAttrSet(replicaFQID, "id"),
					resource.TestCheckResourceAttrSet(replicaFQID, "password"),
					resource.TestCheckResourceAttrSet(replicaFQID, "hostname"),
					resource.TestCheckResourceAttrSet(replicaFQID, "username"),
					resource.TestCheckResourceAttrSet(replicaFQID, "port"),
					resource.TestCheckResourceAttr(replicaFQID, "milli_cpu", "500"),
					resource.TestCheckResourceAttr(replicaFQID, "memory_gb", "2"),
					resource.TestCheckResourceAttr(replicaFQID, "region_code", "us-east-1"),
					resource.TestCheckResourceAttr(replicaFQID, "ha_replicas", "0"),
					resource.TestCheckResourceAttr(replicaFQID, "sync_replicas", "0"),
					resource.TestCheckResourceAttrSet(replicaFQID, "read_replica_source"),
					resource.TestCheckNoResourceAttr(replicaFQID, "vpc_id"),
				),
			},
			// Update replica name
			{
				Config: getServiceConfig(t, primaryConfig, replicaConfig.WithName(replicaRenamed)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(replicaFQID, "name", replicaRenamed),
				),
			},
			// Test creating a second read replica
			{
				Config: getServiceConfig(t, primaryConfig, replicaConfig, extraReplicaConfig),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(replicaFQID, "name", replicaRenamed),
					resource.TestCheckResourceAttr(extraFQID, "name", extraReplicaConfig.Name),
				),
			},
			// Do a compute resize
			{
				Config: getServiceConfig(t, primaryConfig, replicaConfig.WithSpec(1000, 4)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(replicaFQID, "milli_cpu", "1000"),
					resource.TestCheckResourceAttr(replicaFQID, "memory_gb", "4"),
				),
			},
			// Check adding HA returns an error
			{
				Config:      getServiceConfig(t, primaryConfig, replicaConfig.WithEnableHAReplica(true)),
				ExpectError: regexp.MustCompile(errReplicaWithHA),
			},
			// Check removing read_replica_source returns an error
			{
				Config:      getServiceConfig(t, primaryConfig, replicaConfig.WithEnableHAReplica(false).WithReadReplica("")),
				ExpectError: regexp.MustCompile(errUpdateReplicaSource),
			},
			// Check changing read_replica_source returns an error
			{
				Config:      getServiceConfig(t, primaryConfig, extraConfig, replicaConfig.WithReadReplica(extraFQID+".id")),
				ExpectError: regexp.MustCompile(errUpdateReplicaSource),
			},
			// Check enabling read_replica_source returns an error
			{
				Config:      getServiceConfig(t, primaryConfig.WithReadReplica(extraFQID+".id"), extraConfig, replicaConfig.WithReadReplica(primaryFQID+".id")),
				ExpectError: regexp.MustCompile(errUpdateReplicaSource),
			},
			// Test creating a read replica from a read replica returns an error
			{
				Config:      getServiceConfig(t, primaryConfig, replicaConfig, extraReplicaConfig.WithReadReplica(replicaFQID+".id")),
				ExpectError: regexp.MustCompile(errReplicaFromFork),
			},
			// Remove Replica
			{
				Config: getServiceConfig(t, primaryConfig),
				Check: func(state *terraform.State) error {
					resources := state.RootModule().Resources
					if _, ok := resources[replicaFQID]; ok {
						return errors.New("expected replica to be deleted")
					}
					return nil
				},
			},
		},
	})
}

func TestServiceResource_Read_Replica_Nodes(t *testing.T) {
	const (
		primaryName = "primary"
		replicaName = "read_replica"
		primaryFQID = "timescale_service." + primaryName
		replicaFQID = "timescale_service." + replicaName
	)
	var (
		primaryConfig = &ServiceConfig{
			ResourceName: primaryName,
			Name:         testServiceName("replica-nodes"),
		}
		replicaConfig = &ServiceConfig{
			ResourceName:      replicaName,
			Name:              testServiceName("replica-nodes-replica"),
			ReadReplicaSource: primaryFQID + ".id",
			MilliCPU:          500,
			MemoryGB:          2,
		}
	)
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			// Create read replica with 2 nodes
			{
				Config: getServiceConfig(t, primaryConfig, replicaConfig.WithReadReplicaNodes(2)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet(replicaFQID, "id"),
					resource.TestCheckResourceAttrSet(replicaFQID, "hostname"),
					resource.TestCheckResourceAttr(replicaFQID, "read_replica_nodes", "2"),
					resource.TestCheckResourceAttrSet(replicaFQID, "read_replica_source"),
				),
			},
			// Scale up to 3 nodes
			{
				Config: getServiceConfig(t, primaryConfig, replicaConfig.WithReadReplicaNodes(3)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(replicaFQID, "read_replica_nodes", "3"),
				),
			},
			// Scale down to 1 node
			{
				Config: getServiceConfig(t, primaryConfig, replicaConfig.WithReadReplicaNodes(1)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(replicaFQID, "read_replica_nodes", "1"),
				),
			},
			// Replica-specific parameters from issue #120
			{
				Config: getServiceConfig(t, primaryConfig, replicaConfig.WithPostgresParameters(map[string]string{
					"hot_standby_feedback":        "on",
					"max_standby_streaming_delay": "5min",
				})),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(replicaFQID, "postgres_parameters.hot_standby_feedback", "on"),
					resource.TestCheckResourceAttr(replicaFQID, "postgres_parameters.max_standby_streaming_delay", "5min"),
					testAccCheckLiveParameter(t, replicaFQID, "hot_standby_feedback", "on"),
					testAccCheckLiveParameter(t, replicaFQID, "max_standby_streaming_delay", "5min"),
				),
			},
			// Session-level parameters cannot be set on a read replica
			{
				Config: getServiceConfig(t, primaryConfig, replicaConfig.WithPostgresParameters(map[string]string{
					"hot_standby_feedback":        "on",
					"max_standby_streaming_delay": "5min",
					"work_mem":                    "16MB",
				})),
				ExpectError: regexp.MustCompile("is not user-editable on this service"),
			},
		},
	})
}

func TestServiceResource_Read_Replica_Nodes_Validation(t *testing.T) {
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			// Error: read_replica_nodes without read_replica_source
			{
				Config: getServiceConfig(t, (&ServiceConfig{
					Name:         "test-replica-nodes-no-source",
					ResourceName: "resource",
				}).WithReadReplicaNodes(2)),
				ExpectError: regexp.MustCompile(errReadReplicaNodesWithoutSrc),
			},
		},
	})
}

func TestServiceResource_HA_Validation(t *testing.T) {
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			{
				Config: getServiceConfig(t, (&ServiceConfig{
					Name:         "test-ha-validation",
					ResourceName: "resource",
				}).WithHAReplicasAndSync(1, 1)),
				ExpectError: regexp.MustCompile("sync_replicas can only be 1 when ha_replicas = 2"),
			},
			{
				Config: getServiceConfig(t, (&ServiceConfig{
					Name:         "test-ha-conflict",
					ResourceName: "resource",
					//EnableHAReplica: false,
				}).WithHAReplicasCount(1).WithEnableHAReplica(false)),
				ExpectError: regexp.MustCompile("cannot set enable_ha_replica as false together with ha_replicas > 0"),
			},
			{
				Config: getServiceConfig(t, (&ServiceConfig{
					Name:         "test-ha-conflict-2",
					ResourceName: "resource",
				}).WithHAReplicasCount(0).WithEnableHAReplica(true)),
				ExpectError: regexp.MustCompile("cannot set enable_ha_replica as true together with ha_replicas = 0"),
			},
		},
	})
}

func TestServiceResource_Platform_Validation(t *testing.T) {
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			{
				Config: providerConfig + `
resource "timescale_service" "gcp_standard" {
  name        = "tf-gcp-standard"
  milli_cpu   = 500
  memory_gb   = 2
  region_code = "gcp-europe-west1"
}`,
				ExpectError: regexp.MustCompile(`GCP\s+regions\s+only\s+run\s+FLUID\s+services`),
			},
			{
				Config: providerConfig + `
resource "timescale_service" "gcp_vpc" {
  name        = "tf-gcp-vpc"
  platform    = "FLUID"
  milli_cpu   = 250
  memory_gb   = 2
  region_code = "gcp-europe-west1"
  vpc_id      = 1
}`,
				ExpectError: regexp.MustCompile(`vpc_id\s+is\s+not\s+available\s+in\s+GCP\s+region`),
			},
			{
				Config: providerConfig + `
resource "timescale_service" "fluid_defaults" {
  name     = "tf-fluid-defaults"
  platform = "FLUID"
}`,
				ExpectError: regexp.MustCompile(`milli_cpu\s+and\s+memory_gb\s+must\s+be\s+set\s+for\s+a\s+FLUID\s+service`),
			},
			{
				Config: providerConfig + `
resource "timescale_service" "fluid_ratio" {
  name      = "tf-fluid-ratio"
  platform  = "FLUID"
  milli_cpu = 500
  memory_gb = 2
}`,
				ExpectError: regexp.MustCompile(`FLUID\s+service\s+has\s+8\s+GB\s+of\s+memory\s+per\s+CPU`),
			},
			{
				Config: providerConfig + `
resource "timescale_service" "fluid_pooler" {
  name                      = "tf-fluid-pooler"
  platform                  = "FLUID"
  milli_cpu                 = 250
  memory_gb                 = 2
  connection_pooler_enabled = true
}`,
				ExpectError: regexp.MustCompile(`connection_pooler_enabled\s+is\s+not\s+available\s+for\s+FLUID\s+services`),
			},
			{
				Config: providerConfig + `
resource "timescale_service" "standard_ratio" {
  name      = "tf-standard-ratio"
  milli_cpu = 250
  memory_gb = 2
}`,
				ExpectError: regexp.MustCompile(`STANDARD\s+service\s+has\s+4\s+GB\s+of\s+memory\s+per\s+CPU`),
			},
		},
	})
}

func TestServiceResource_With_Exporter(t *testing.T) {
	serviceConfig := fmt.Sprintf(`
resource "timescale_metric_exporter" "test_datadog" {
  name   = "test-datadog"
  region = "us-east-1"
  datadog = {
    api_key = "test"
    site    = "datadoghq.com"
  }
}
resource "timescale_service" "resource" {
  name               = %q
  milli_cpu          = 1000
  memory_gb          = 4
  region_code        = "us-east-1"
  metric_exporter_id = timescale_metric_exporter.test_datadog.id
}
`, testServiceName("metric-exporter"))
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			{
				Config: providerConfig + serviceConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("timescale_service.resource", "id"),
					resource.TestCheckResourceAttrSet("timescale_service.resource", "metric_exporter_id"),
				),
			},
		},
	})
}

func TestServiceResource_BackupRegion(t *testing.T) {
	name := testServiceName("backup-region")
	config := &ServiceConfig{Name: name, ResourceName: "resource"}
	const res = "timescale_service.resource"
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			// Create with a backup region.
			{
				Config: getServiceConfig(t, config.WithBackupRegion("eu-central-1")),
				Check:  resource.TestCheckResourceAttr(res, "backup_region", "eu-central-1"),
			},
			// Change it: the old region is removed and the new one added.
			{
				Config: getServiceConfig(t, config.WithBackupRegion("us-west-2")),
				Check:  resource.TestCheckResourceAttr(res, "backup_region", "us-west-2"),
			},
			// Import reads the backup region from the API.
			{
				ResourceName:            res,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"password", "timeouts", "postgres_parameters"},
			},
			// Unset it: cross-region backups are disabled.
			{
				Config: getServiceConfig(t, config.WithBackupRegion("")),
				Check:  resource.TestCheckNoResourceAttr(res, "backup_region"),
			},
			// Enable it again on an existing service.
			{
				Config: getServiceConfig(t, config.WithBackupRegion("eu-central-1")),
				Check:  resource.TestCheckResourceAttr(res, "backup_region", "eu-central-1"),
			},
		},
	})
}

func TestServiceResource_Timeout(t *testing.T) {
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			{
				Config: newServiceConfig(ServiceConfig{
					Name: testServiceName("timeout"),
					Timeouts: Timeouts{
						Create: "1s",
					},
				}),
				ExpectError: regexp.MustCompile(ErrCreateTimeout),
			},
		},
	})
}

func TestServiceResource_CustomConf(t *testing.T) {
	serviceName := testServiceName("custom-conf")
	// Test resource creation succeeds and update is not allowed
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			// Invalid conf millicpu & memory invalid ratio
			{
				Config: newServiceCustomConfig("invalid", ServiceConfig{
					Name:     "test-service-conf",
					MilliCPU: 2000,
					MemoryGB: 2,
				}),
				ExpectError: regexp.MustCompile(ErrInvalidAttribute),
			},
			// Invalid conf storage invalid value
			{
				Config: newServiceCustomConfig("invalid", ServiceConfig{
					Name:     "test-service-conf",
					MilliCPU: 500,
					MemoryGB: 3,
				}),
				ExpectError: regexp.MustCompile(ErrInvalidAttribute),
			},
			// Invalid conf storage invalid region
			{
				Config: newServiceCustomConfig("invalid", ServiceConfig{
					RegionCode: "test-invalid-region",
				}),
				ExpectError: regexp.MustCompile(ErrInvalidAttribute),
			},
			// Create with custom conf and region
			{
				Config: newServiceCustomConfig("custom", ServiceConfig{
					Name:       serviceName,
					RegionCode: "eu-central-1",
					MilliCPU:   1000,
					MemoryGB:   4,
					Password:   "test123456789",
				}),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.custom", "name", serviceName),
					resource.TestCheckResourceAttr("timescale_service.custom", "password", "test123456789"),
					resource.TestCheckResourceAttr("timescale_service.custom", "region_code", "eu-central-1"),
					resource.TestCheckNoResourceAttr("timescale_service.custom", "vpc_id"),
				),
			},
		},
	})
}

func TestServiceResource_Import(t *testing.T) {
	config := newServiceConfig(ServiceConfig{Name: testServiceName("import")})
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			// Create the service to import
			{
				Config: config,
			},
			// Import the resource. This step compares the resource attributes for "test" defined above with the imported resource
			// "test_import" defined in the config for this step. This check is done by specifying the ImportStateVerify configuration option.
			{
				Check: func(_ *terraform.State) error {
					time.Sleep(10 * time.Second)
					return nil
				},
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"password"},
				ImportStateIdFunc: func(state *terraform.State) (string, error) {
					resources := state.RootModule().Resources
					for name, r := range resources {
						if name == "timescale_service.resource" {
							return r.Primary.ID, nil
						}
					}
					return "", errors.New("import ID not found")
				},
				ResourceName: "timescale_service.resource_import",
				Config: config + ` 
				resource "timescale_service" "resource_import" {}
				`,
			},
			// Import the resource. This step compares the replica resource attributes for "test" defined above with the imported resource
			// "test_import" defined in the config for this step. This check is done by specifying the ImportStateVerify configuration option.
			{
				Check: func(_ *terraform.State) error {
					time.Sleep(10 * time.Second)
					return nil
				},
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"password"},
				ImportStateIdFunc: func(state *terraform.State) (string, error) {
					resources := state.RootModule().Resources
					for name, r := range resources {
						if name == "timescale_service.resource_replica.0" {
							return r.Primary.ID, nil
						}
					}
					return "", errors.New("import ID for replica not found")
				},
				ResourceName: "timescale_service.resource_replica_import[0]",
				Config: config + `
				resource "timescale_service" "resource_replica_import" {
				  count = 1
				}
				`,
			},
		},
	})
}

func newServiceConfig(config ServiceConfig) string {
	if config.Timeouts.Create == "" {
		config.Timeouts.Create = "30m"
	}
	return providerConfig + fmt.Sprintf(`
				resource "timescale_service" "resource" {
					name = %q
					timeouts = {
						create = %q
					}
				}
				resource "timescale_service" "resource_replica" {
				  count = 1
				  read_replica_source = timescale_service.resource.id
				  name                = "%s replica"
					timeouts = {
						create = %q
					}
				}`, config.Name, config.Timeouts.Create, config.Name, config.Timeouts.Create)
}

func newServiceCustomConfig(resourceName string, config ServiceConfig) string {
	if config.Timeouts.Create == "" {
		config.Timeouts.Create = "30m"
	}

	passwordLine := ""
	if config.Password != "" {
		passwordLine = fmt.Sprintf("\n\t\tpassword = %q", config.Password)
	}

	return providerConfig + fmt.Sprintf(`
		resource "timescale_service" "%s" {
			name = %q
			timeouts = {
				create = %q
			}
			milli_cpu  = %d
			memory_gb  = %d
			region_code = %q%s
		}`, resourceName, config.Name, config.Timeouts.Create, config.MilliCPU, config.MemoryGB, config.RegionCode, passwordLine)
}

type ServiceConfig struct {
	ResourceName       string
	Name               string
	Timeouts           Timeouts
	MilliCPU           int64
	MemoryGB           int64
	RegionCode         string
	EnableHAReplica    *bool
	HAReplicas         *int64
	SyncReplicas       *int64
	VpcID              int64
	ReadReplicaSource  string
	ReadReplicaNodes   *int64
	Pooler             bool
	DataTiering        bool
	Environment        string
	Password           string
	PasswordWo         string
	PasswordWoVersion  *int64
	MetricExporterID   string
	LogExporterID      string
	PostgresParameters map[string]string
	BackupRegion       string
}

type Timeouts struct {
	Create string
}

func (c *ServiceConfig) WithName(name string) *ServiceConfig {
	c.Name = name
	return c
}

func (c *ServiceConfig) WithMetricExporterID(id string) *ServiceConfig {
	c.MetricExporterID = id
	return c
}

func (c *ServiceConfig) WithLogExporterID(id string) *ServiceConfig {
	c.LogExporterID = id
	return c
}

func (c *ServiceConfig) WithEnvironment(name string) *ServiceConfig {
	c.Environment = name
	return c
}

func (c *ServiceConfig) WithSpec(milliCPU, memoryGB int64) *ServiceConfig {
	c.MilliCPU = milliCPU
	c.MemoryGB = memoryGB
	return c
}

func (c *ServiceConfig) WithVPC(id int64) *ServiceConfig {
	c.VpcID = id
	return c
}

func (c *ServiceConfig) WithEnableHAReplica(enableHAReplica bool) *ServiceConfig {
	c.EnableHAReplica = &enableHAReplica
	return c
}

func (c *ServiceConfig) WithHAReplicasAndSync(haReplicas, syncReplicas int64) *ServiceConfig {
	c.HAReplicas = &haReplicas
	c.SyncReplicas = &syncReplicas
	return c
}

func (c *ServiceConfig) WithHAReplicasCount(haReplicas int64) *ServiceConfig {
	c.HAReplicas = &haReplicas
	return c
}

func (c *ServiceConfig) WithSyncReplicas(syncReplicas int64) *ServiceConfig {
	c.SyncReplicas = &syncReplicas
	return c
}
func (c *ServiceConfig) WithPooler(pooler bool) *ServiceConfig {
	c.Pooler = pooler
	return c
}

func (c *ServiceConfig) WithDataTiering(enabled bool) *ServiceConfig {
	c.DataTiering = enabled
	return c
}

func (c *ServiceConfig) WithReadReplica(source string) *ServiceConfig {
	c.ReadReplicaSource = source
	return c
}

func (c *ServiceConfig) WithReadReplicaNodes(nodes int64) *ServiceConfig {
	c.ReadReplicaNodes = &nodes
	return c
}

func (c *ServiceConfig) WithPasswordWo(password string, version int64) *ServiceConfig {
	c.PasswordWo = password
	c.PasswordWoVersion = &version
	return c
}

func (c *ServiceConfig) WithPostgresParameters(params map[string]string) *ServiceConfig {
	c.PostgresParameters = params
	return c
}

func (c *ServiceConfig) WithBackupRegion(region string) *ServiceConfig {
	c.BackupRegion = region
	return c
}

func (c *ServiceConfig) String(t *testing.T) string {
	c.setDefaults()
	b := &strings.Builder{}
	write := func(format string, a ...any) {
		_, err := fmt.Fprintf(b, format, a...)
		require.NoError(t, err)
	}
	_, err := fmt.Fprintf(b, "\n\n resource timescale_service %q { \n", c.ResourceName)
	require.NoError(t, err)
	if c.Name != "" {
		write("name = %q \n", c.Name)
	}
	if c.ReadReplicaSource != "" {
		write("read_replica_source = %s \n", c.ReadReplicaSource)
	}
	if c.ReadReplicaNodes != nil {
		write("read_replica_nodes = %d \n", *c.ReadReplicaNodes)
	}
	if c.EnableHAReplica != nil {
		write("enable_ha_replica = %t \n", *c.EnableHAReplica)
	}
	if c.HAReplicas != nil {
		write("ha_replicas = %d \n", *c.HAReplicas)
	}
	if c.SyncReplicas != nil {
		write("sync_replicas = %d \n", *c.SyncReplicas)
	}
	if c.Pooler {
		write("connection_pooler_enabled = %t \n", c.Pooler)
	}
	if c.DataTiering {
		write("data_tiering_enabled = %t \n", c.DataTiering)
	}
	if c.Environment != "" {
		write("environment_tag = %q \n", c.Environment)
	}
	if c.RegionCode != "" {
		write("region_code = %q \n", c.RegionCode)
	}
	if c.VpcID != 0 {
		write("vpc_id = %d \n", c.VpcID)
	}
	if c.MetricExporterID != "" {
		write("metric_exporter_id = %s \n", c.MetricExporterID)
	}
	if c.LogExporterID != "" {
		write("log_exporter_id = %s \n", c.LogExporterID)
	}
	if c.PasswordWo != "" {
		write("password_wo = %q \n", c.PasswordWo)
	}
	if c.PasswordWoVersion != nil {
		write("password_wo_version = %d \n", *c.PasswordWoVersion)
	}
	if c.BackupRegion != "" {
		write("backup_region = %q \n", c.BackupRegion)
	}
	if c.PostgresParameters != nil {
		write("postgres_parameters = {\n")
		for _, k := range slices.Sorted(maps.Keys(c.PostgresParameters)) {
			write("  %q = %q\n", k, c.PostgresParameters[k])
		}
		write("}\n")
	}
	write(`
			milli_cpu  = %d
			memory_gb  = %d
			timeouts = {
				create = %q
			}`+"\n",
		c.MilliCPU, c.MemoryGB, c.Timeouts.Create)
	write("}")
	return b.String()
}

func (c *ServiceConfig) setDefaults() {
	if c.MilliCPU == 0 {
		c.MilliCPU = 500
	}
	if c.MemoryGB == 0 {
		c.MemoryGB = 2
	}
	if c.Timeouts.Create == "" {
		c.Timeouts.Create = "30m"
	}
}

// getServiceConfig returns a configuration for a test step.
func getServiceConfig(t *testing.T, cfgs ...*ServiceConfig) string {
	res := strings.Builder{}
	res.WriteString(providerConfig)
	for _, cfg := range cfgs {
		res.WriteString(cfg.String(t))
	}
	return res.String()
}

func TestServiceResource_WriteOnlyPassword(t *testing.T) {
	config := &ServiceConfig{
		Name:         testServiceName("wo-password"),
		ResourceName: "wo_password",
	}
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			{
				Config: getServiceConfig(t, config.WithPasswordWo("initial-password-123", 1)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("timescale_service.wo_password", "id"),
					resource.TestCheckResourceAttrSet("timescale_service.wo_password", "hostname"),
					resource.TestCheckResourceAttr("timescale_service.wo_password", "password_wo_version", "1"),
				),
			},
			{
				Config: getServiceConfig(t, config.WithPasswordWo("updated-password-456", 2)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("timescale_service.wo_password", "password_wo_version", "2"),
				),
			},
		},
	})
}

func TestServiceResource_PasswordConflict(t *testing.T) {
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			{
				Config: providerConfig + `
					resource "timescale_service" "conflict" {
						name                = "tf-pw-conflict-test"
						password            = "test123456789"
						password_wo         = "test456789012"
						password_wo_version = 1
					}`,
				ExpectError: regexp.MustCompile(`Invalid Attribute Combination`),
			},
		},
	})
}

// testAccClient returns an API client authenticated with the acceptance test credentials.
func testAccClient(t *testing.T) *tsClient.Client {
	t.Helper()
	c := tsClient.NewClient("", os.Getenv("TF_VAR_ts_project_id"), "test", "test")
	require.NoError(t, tsClient.JWTFromCC(c, os.Getenv("TF_VAR_ts_access_key"), os.Getenv("TF_VAR_ts_secret_key")))
	return c
}

// testAccCheckLiveParameter asserts the running value of a parameter on the service
// behind resourceName, independent of Terraform state.
func testAccCheckLiveParameter(t *testing.T, resourceName, param, want string) resource.TestCheckFunc {
	return func(state *terraform.State) error {
		rs, ok := state.RootModule().Resources[resourceName]
		if !ok {
			return fmt.Errorf("resource %s not found in state", resourceName)
		}
		p, err := testAccClient(t).GetPostgresParameters(context.Background(), rs.Primary.ID)
		if err != nil {
			return err
		}
		entry, ok := buildParameterCatalog(p)[param]
		if !ok {
			return fmt.Errorf("parameter %s not reported by the API", param)
		}
		if !parameterValueEqual(entry, want) {
			return fmt.Errorf("parameter %s: want %s, service reports %s", param, want, formatParameterValue(entry))
		}
		return nil
	}
}
