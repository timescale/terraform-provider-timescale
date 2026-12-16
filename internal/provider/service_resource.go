package provider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"

	tsClient "github.com/timescale/terraform-provider-timescale/internal/client"
)

// Ensure provider defined types fully satisfy framework interfaces.
var _ resource.Resource = &serviceResource{}
var _ resource.ResourceWithImportState = &serviceResource{}
var _ resource.ResourceWithModifyPlan = &serviceResource{}
var _ resource.ResourceWithValidateConfig = &serviceResource{}

const (
	ErrCreateTimeout              = "Error waiting for service creation"
	ErrUpdateService              = "Error updating service"
	ErrInvalidAttribute           = "Invalid Attribute Value"
	errReplicaFromFork            = "cannot create a read replica from a read replica or fork"
	errReplicaWithHA              = "cannot create a read replica with HA enabled"
	errUpdateReplicaSource        = "cannot update read replica source"
	errAttachExporter             = "error attaching exporter to service"
	errDetachExporter             = "error detaching exporter form service"
	errHAFieldConflict            = "cannot set enable_ha_replica as false together with ha_replicas > 0"
	errHAFieldConflict2           = "cannot set enable_ha_replica as true together with ha_replicas = 0"
	errSyncReplicaInvalidConfig   = "sync_replicas can only be 1 when ha_replicas = 2"
	errReadReplicaNodesWithoutSrc = "read_replica_nodes can only be set when read_replica_source is specified"
	errFluidNeedsCompute          = "milli_cpu and memory_gb must be set for a FLUID service: the defaults are STANDARD sizes"
	errFluidNoPooler              = "connection_pooler_enabled is not available for FLUID services"
	errGCPNeedsFluid              = "region %s is a GCP region: set platform = \"FLUID\", GCP regions only run FLUID services"
	errGCPNoVPC                   = "vpc_id is not available in GCP region %s"
	errReplicaPlatform            = "the read replica source is a FLUID service: set platform = \"FLUID\" and milli_cpu and memory_gb on the read replica"
	DefaultMilliCPU               = 500
	DefaultMemoryGB               = 2

	PlatformStandard = "STANDARD"
	PlatformFluid    = "FLUID"

	// Memory per CPU: STANDARD services have 4 GB per CPU, FLUID services 8 GB per CPU.
	standardMilliCPUPerGB = 250
	fluidMilliCPUPerGB    = 125
)

var (
	memorySizes   = []int64{2, 4, 8, 16, 32, 64, 128, 192, 256, 384, 512}
	milliCPUSizes = []int64{250, 500, 1000, 2000, 4000, 8000, 16000, 32000, 48000, 64000}
)

func NewServiceResource() resource.Resource {
	return &serviceResource{}
}

// serviceResource defines the resource implementation.
type serviceResource struct {
	client *tsClient.Client
}

// serviceResourceModel maps the resource schema data.
type serviceResourceModel struct {
	ID                      types.String   `tfsdk:"id"`
	Name                    types.String   `tfsdk:"name"`
	Timeouts                timeouts.Value `tfsdk:"timeouts"`
	MilliCPU                types.Int64    `tfsdk:"milli_cpu"`
	StorageGB               types.Int64    `tfsdk:"storage_gb"`
	MemoryGB                types.Int64    `tfsdk:"memory_gb"`
	Password                types.String   `tfsdk:"password"`
	PasswordWo              types.String   `tfsdk:"password_wo"`
	PasswordWoVersion       types.Int64    `tfsdk:"password_wo_version"`
	Hostname                types.String   `tfsdk:"hostname"`
	Port                    types.Int64    `tfsdk:"port"`
	ReplicaHostname         types.String   `tfsdk:"replica_hostname"`
	ReplicaPort             types.Int64    `tfsdk:"replica_port"`
	PoolerHostname          types.String   `tfsdk:"pooler_hostname"`
	PoolerPort              types.Int64    `tfsdk:"pooler_port"`
	Username                types.String   `tfsdk:"username"`
	RegionCode              types.String   `tfsdk:"region_code"`
	Platform                types.String   `tfsdk:"platform"`
	EnableHAReplica         types.Bool     `tfsdk:"enable_ha_replica"`
	HAReplicas              types.Int64    `tfsdk:"ha_replicas"`
	SyncReplicas            types.Int64    `tfsdk:"sync_replicas"`
	Paused                  types.Bool     `tfsdk:"paused"`
	ReadReplicaSource       types.String   `tfsdk:"read_replica_source"`
	ReadReplicaNodes        types.Int64    `tfsdk:"read_replica_nodes"`
	VpcID                   types.Int64    `tfsdk:"vpc_id"`
	ConnectionPoolerEnabled types.Bool     `tfsdk:"connection_pooler_enabled"`
	DataTieringEnabled      types.Bool     `tfsdk:"data_tiering_enabled"`
	EnvironmentTag          types.String   `tfsdk:"environment_tag"`
	MetricExporterID        types.String   `tfsdk:"metric_exporter_id"`
	LogExporterID           types.String   `tfsdk:"log_exporter_id"`
	PostgresParameters      types.Map      `tfsdk:"postgres_parameters"`
	BackupRegion            types.String   `tfsdk:"backup_region"`
}

func (r *serviceResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	tflog.Trace(ctx, "ServiceResource.Metadata")
	resp.TypeName = req.ProviderTypeName + "_service"
}

// Schema defines the schema for the service resource.
func (r *serviceResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	tflog.Trace(ctx, "ServiceResource.Schema")
	resp.Schema = schema.Schema{
		// This description is used by the documentation generator and the language server.
		MarkdownDescription: `A Service is a TimescaleDB instance.
Supported providers: AWS, Azure and GCP, though there's no VPC support yet on Azure and GCP.
AWS and Azure region naming is official, with the caveat that Azure regions
have the prefix "az-" before, such as az-eastus2 or az-westeurope.
GCP regions have the prefix "gcp-", such as gcp-europe-west1, and only run FLUID services: set platform = "FLUID".

Please note that when updating the vpc_id attribute, it is possible to encounter a "no Endpoint for that service id exists" error. 
The change has been taken into account but must still be propagated. You can run "terraform refresh" shortly to get the updated data.`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Service ID is the unique identifier for this service.",
				Description:         "service id",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Service Name is the configurable name assigned to this resource. If none is provided, a default will be generated by the provider.",
				Description:         "service name",
				Optional:            true,
				// If the name attribute is absent, the provider will generate a default.
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"milli_cpu": schema.Int64Attribute{
				MarkdownDescription: "Milli CPU",
				Description:         "Milli CPU",
				Optional:            true,
				Computed:            true,
				Default:             int64default.StaticInt64(DefaultMilliCPU),
				Validators: []validator.Int64{
					int64validator.OneOf(milliCPUSizes...),
				},
			},
			"enable_ha_replica": schema.BoolAttribute{
				MarkdownDescription: "Enable HA Replica (deprecated - use ha_replicas and sync_replicas instead)",
				Description:         "Enable HA Replica (deprecated - use ha_replicas and sync_replicas instead)",
				Optional:            true,
				DeprecationMessage:  "This field is deprecated. Use ha_replicas and sync_replicas fields instead for more granular HA configuration.",
			},
			"ha_replicas": schema.Int64Attribute{
				MarkdownDescription: "Number of HA replicas (0, 1 or 2). Modes: 1 for 'High availability'; 2 'Highest availability'. Async replicas (i.e. 'High performance' mode) will be created by default if sync_replicas is not set.",
				Description:         "Number of HA replicas (0, 1 or 2). Modes: 1 for 'High availability'; 2 'Highest availability'. Async replicas (i.e. 'High performance' mode) will be created by default if sync_replicas is not set.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
				Validators: []validator.Int64{
					int64validator.Between(0, 2),
				},
			},
			"sync_replicas": schema.Int64Attribute{
				MarkdownDescription: "Number of synchronous replicas (0 or 1). Set to 1 to enable 'High data integrity mode' (1 Sync and 1 Async replicas). To set sync_replicas to 1, you must also set ha_replicas to 2.",
				Description:         "Number of synchronous replicas (0 or 1). Set to 1 to enable 'High data integrity mode' (1 Sync and 1 Async replicas). To set sync_replicas to 1, you must also set ha_replicas to 2.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
				Validators: []validator.Int64{
					int64validator.Between(0, 1),
				},
			},
			"read_replica_source": schema.StringAttribute{
				MarkdownDescription: "If set, this database will be a read replica of the provided source database. The region must be the same as the source, or if omitted will be handled by the provider",
				Description:         "If set, this database will be a read replica of the provided source database. The region must be the same as the source, or if omitted will be handled by the provider",
				Optional:            true,
			},
			"read_replica_nodes": schema.Int64Attribute{
				MarkdownDescription: "Number of read replica nodes (1-10). Only applicable when read_replica_source is set. Defaults to 1.",
				Description:         "Number of read replica nodes (1-10). Only applicable when read_replica_source is set. Defaults to 1.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
				Validators: []validator.Int64{
					int64validator.Between(1, 10),
				},
			},
			"storage_gb": schema.Int64Attribute{
				MarkdownDescription: "Deprecated: Storage GB",
				Description:         "Deprecated: Storage GB",
				Optional:            true,
				DeprecationMessage:  "This field is ignored. With the new usage-based storage Timescale automatically allocates the disk space needed by your service and you only pay for the disk space you use.",
			},
			"memory_gb": schema.Int64Attribute{
				MarkdownDescription: "Memory GB",
				Description:         "Memory GB",
				Optional:            true,
				Computed:            true,
				Default:             int64default.StaticInt64(DefaultMemoryGB),
				Validators:          []validator.Int64{int64validator.OneOf(memorySizes...)},
			},
			"timeouts": timeouts.Attributes(ctx, timeouts.Opts{
				Create: true,
			}),
			"password": schema.StringAttribute{
				Description:         "The Postgres password for this service. For read replicas, the password is synchronized with the parent service. If not explicitly set for a read replica, it will be null in the state. To maintain the password in state, set this attribute to match the parent service's password.",
				MarkdownDescription: "The Postgres password for this service. **Note for read replicas:** Read replicas automatically synchronize their password with the parent service. If not explicitly set for a read replica, the password will be `null` in the Terraform state. To maintain the password in state, set this attribute to match the parent service's password.",
				Optional:            true,
				Computed:            true,
				Sensitive:           true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.String{
					stringvalidator.ConflictsWith(path.MatchRoot("password_wo")),
					stringvalidator.PreferWriteOnlyAttribute(path.MatchRoot("password_wo")),
				},
			},
			"password_wo": schema.StringAttribute{
				Description:         "Write-only alternative to password. The value will not be stored in Terraform state. Conflicts with password. Requires Terraform 1.11+.",
				MarkdownDescription: "Write-only alternative to `password`. The value will **not** be stored in Terraform state. Conflicts with `password`. Requires Terraform 1.11+.",
				Optional:            true,
				WriteOnly:           true,
				Validators: []validator.String{
					stringvalidator.ConflictsWith(path.MatchRoot("password")),
				},
			},
			"password_wo_version": schema.Int64Attribute{
				Description:         "A version number for password_wo. Incrementing this value will trigger a password update on the next apply.",
				MarkdownDescription: "A version number for `password_wo`. Incrementing this value will trigger a password update on the next apply.",
				Optional:            true,
			},
			"hostname": schema.StringAttribute{
				Description:         "The hostname for this service",
				MarkdownDescription: "The hostname for this service",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					useStateUnlessToggleChangesString("vpc_id"),
				},
			},
			"port": schema.Int64Attribute{
				Description:         "The port for this service",
				MarkdownDescription: "The port for this service",
				Computed:            true,
				PlanModifiers: []planmodifier.Int64{
					useStateUnlessToggleChangesInt64("vpc_id"),
				},
			},
			"replica_hostname": schema.StringAttribute{
				MarkdownDescription: "Hostname of the HA-Replica of this service.",
				Description:         "Hostname of the HA-Replica of this service.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					useStateUnlessToggleChangesString("ha_replicas", "vpc_id"),
				},
			},
			"replica_port": schema.Int64Attribute{
				MarkdownDescription: "Port of the HA-Replica of this service.",
				Description:         "Port of the HA-Replica of this service.",
				Computed:            true,
				PlanModifiers: []planmodifier.Int64{
					useStateUnlessToggleChangesInt64("ha_replicas", "vpc_id"),
				},
			},
			"pooler_hostname": schema.StringAttribute{
				MarkdownDescription: "Hostname of the pooler of this service.",
				Description:         "Hostname of the pooler of this service.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					useStateUnlessToggleChangesString("connection_pooler_enabled", "vpc_id"),
				},
			},
			"pooler_port": schema.Int64Attribute{
				MarkdownDescription: "Port of the pooler of this service.",
				Description:         "Port of the pooler of this service.",
				Computed:            true,
				PlanModifiers: []planmodifier.Int64{
					useStateUnlessToggleChangesInt64("connection_pooler_enabled", "vpc_id"),
				},
			},
			"connection_pooler_enabled": schema.BoolAttribute{
				MarkdownDescription: "Set connection pooler status for this service.",
				Description:         "Set connection pooler status for this service.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"data_tiering_enabled": schema.BoolAttribute{
				MarkdownDescription: "Enable [data tiering](https://www.tigerdata.com/docs/learn/data-lifecycle/storage/about-storage-tiers) (low-cost object storage tier on Tiger-managed S3) for this service. Available on Scale and Enterprise plans only. When set to `true`, the OSM functions (`add_tiering_policy`, `tier_chunk`, `remove_tiering_policy`) become available on the service. **Cannot be disabled via Terraform** — to disable, contact Tiger Data support.",
				Description:         "Enable data tiering (low-cost object storage tier on Tiger-managed S3) for this service. Available on Scale and Enterprise plans only. Cannot be disabled via Terraform.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"environment_tag": schema.StringAttribute{
				MarkdownDescription: "Set environment tag for this service.",
				Description:         "Set environment tag for this service.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.String{stringvalidator.OneOf("DEV", "PROD")},
			},
			"username": schema.StringAttribute{
				Description:         "The Postgres user for this service",
				MarkdownDescription: "The Postgres user for this service",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"region_code": schema.StringAttribute{
				Description:         `The region for this service`,
				MarkdownDescription: "The region for this service.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"platform": schema.StringAttribute{
				MarkdownDescription: "The storage platform the service runs on: `STANDARD` or `FLUID`. " +
					"GCP regions only run `FLUID` services. When unset, the API creates a `STANDARD` service. " +
					"A `FLUID` service has 8 GB of memory per CPU (for example `milli_cpu = 250` with `memory_gb = 2`), " +
					"needs `milli_cpu` and `memory_gb` set, and has no connection pooler. Changing it replaces the service.",
				Description: "The storage platform the service runs on: STANDARD or FLUID. GCP regions only run FLUID services. Changing it replaces the service.",
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{stringvalidator.OneOf(PlatformStandard, PlatformFluid)},
			},
			"vpc_id": schema.Int64Attribute{
				Description:         `The VpcID this service is tied to, only supported in AWS for now.`,
				MarkdownDescription: `The VpcID this service is tied to, only supported in AWS for now.`,
				Optional:            true,
			},
			"paused": schema.BoolAttribute{
				Description:         `Paused status of the service.`,
				MarkdownDescription: `Paused status of the service.`,
				Default:             booldefault.StaticBool(false),
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"metric_exporter_id": schema.StringAttribute{
				Description:         "The Exporter ID attached to this service, only supported in AWS for now",
				MarkdownDescription: "The Exporter ID attached to this service, only supported in AWS for now",
				Optional:            true,
			},
			"log_exporter_id": schema.StringAttribute{
				Description: `The Log Exporter ID attached to this service, only supported in AWS for now.
				WARNING: To complete the logs exporter attachment, a service restart is required.`,
				MarkdownDescription: `The Log Exporter ID attached to this service, only supported in AWS for now.
				WARNING: To complete the logs exporter attachment, a service restart is required.`,
				Optional: true,
			},
			"backup_region": schema.StringAttribute{
				MarkdownDescription: "Region to copy this service's backups to (cross-region backups), for example `eu-central-1`. " +
					"A service can have one backup region. Changing it removes the old region and adds the new one. " +
					"Removing the attribute disables cross-region backups, including ones enabled outside Terraform.",
				Description: "Region to copy this service's backups to (cross-region backups). " +
					"Removing the attribute disables cross-region backups.",
				Optional: true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"postgres_parameters": schema.MapAttribute{
				ElementType: types.StringType,
				Optional:    true,
				MarkdownDescription: "Postgres and TimescaleDB parameters to set on this service, keyed by parameter name. " +
					"Values use postgresql.conf syntax, for example `\"64MB\"`, `\"30s\"`, `\"200\"` or `\"on\"`. " +
					"Memory and time parameters need an explicit unit (`B`, `kB`, `MB`, `GB`, `TB`, `us`, `ms`, `s`, `min`, `h`, `d`), " +
					"except the special values 0 and negative numbers.\n" +
					"Only the keys listed here are managed. **Removing a key stops managing it and leaves the current value in place on the service.** " +
					"Parameters left unmanaged keep whatever value is set in the Tiger Cloud console. " +
					"Some parameters require a service restart of about 30 seconds; the provider applies them and waits for the restart to complete. " +
					"A compute resize re-tunes several parameters; the provider re-applies the listed values after the resize. " +
					"Session-level parameters such as `work_mem` cannot be set on read replicas. " +
					"See the [configuration docs](https://www.tigerdata.com/docs/use-timescale/latest/configuration/customize-configuration).",
				Description: "Postgres parameters to set on this service, keyed by name, in postgresql.conf syntax. Only listed keys are managed; removing a key leaves the value in place.",
				Validators: []validator.Map{
					mapvalidator.KeysAre(stringvalidator.RegexMatches(
						regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_.]*$`),
						"must be a Postgres parameter name such as work_mem or timescaledb.max_background_workers",
					)),
					mapvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1)),
				},
			},
		},
	}
}

// Configure adds the provider configured client to the service resource.
func (r *serviceResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	tflog.Trace(ctx, "ServiceResource.Configure")
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(*tsClient.Client)

	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf("Expected *tsClient.Client, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)

		return
	}

	r.client = client
}

// ValidateConfig checks the rules that depend on the platform and the region.
func (r *serviceResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg serviceResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(validatePlatformConfig(cfg)...)
}

func validatePlatformConfig(cfg serviceResourceModel) diag.Diagnostics {
	var diags diag.Diagnostics
	fluid := cfg.Platform.ValueString() == PlatformFluid

	if region := cfg.RegionCode.ValueString(); isGCPRegion(region) {
		if !cfg.Platform.IsUnknown() && !fluid {
			diags.AddAttributeError(path.Root("platform"), ErrInvalidAttribute, fmt.Sprintf(errGCPNeedsFluid, region))
		}
		if !cfg.VpcID.IsNull() {
			diags.AddAttributeError(path.Root("vpc_id"), ErrInvalidAttribute, fmt.Sprintf(errGCPNoVPC, region))
		}
	}

	if fluid && cfg.ConnectionPoolerEnabled.ValueBool() {
		diags.AddAttributeError(path.Root("connection_pooler_enabled"), ErrInvalidAttribute, errFluidNoPooler)
	}

	milliCPU, memoryGB := cfg.MilliCPU, cfg.MemoryGB
	if cfg.Platform.IsUnknown() || milliCPU.IsUnknown() || memoryGB.IsUnknown() {
		return diags
	}
	if fluid {
		if milliCPU.IsNull() || memoryGB.IsNull() {
			diags.AddAttributeError(path.Root("milli_cpu"), ErrInvalidAttribute, errFluidNeedsCompute)
			return diags
		}
		if milliCPU.ValueInt64() != fluidMilliCPUPerGB*memoryGB.ValueInt64() {
			diags.AddAttributeError(path.Root("milli_cpu"), ErrInvalidAttribute, fmt.Sprintf(
				"a FLUID service has 8 GB of memory per CPU: milli_cpu must be memory_gb * %d, got milli_cpu = %d and memory_gb = %d",
				fluidMilliCPUPerGB, milliCPU.ValueInt64(), memoryGB.ValueInt64()))
		}
		return diags
	}
	if milliCPU.IsNull() {
		return diags
	}
	if memoryGB.IsNull() {
		diags.AddAttributeError(path.Root("memory_gb"), ErrInvalidAttribute, "memory_gb must be set together with milli_cpu")
		return diags
	}
	if milliCPU.ValueInt64() != standardMilliCPUPerGB*memoryGB.ValueInt64() {
		diags.AddAttributeError(path.Root("milli_cpu"), ErrInvalidAttribute, fmt.Sprintf(
			"a STANDARD service has 4 GB of memory per CPU: milli_cpu must be memory_gb * %d, got milli_cpu = %d and memory_gb = %d. "+
				"For 8 GB per CPU, set platform = \"FLUID\"",
			standardMilliCPUPerGB, milliCPU.ValueInt64(), memoryGB.ValueInt64()))
	}
	return diags
}

// servicePlanForPlatform maps the platform attribute to the GraphQL ServicePlan.
// An empty result lets the API choose.
func servicePlanForPlatform(platform types.String) string {
	switch platform.ValueString() {
	case PlatformFluid:
		return "FLUID"
	case PlatformStandard:
		return "PAID"
	default:
		return ""
	}
}

func platformFromServicePlan(servicePlan string) types.String {
	if servicePlan == "FLUID" {
		return types.StringValue(PlatformFluid)
	}
	return types.StringValue(PlatformStandard)
}

func validateHAConfiguration(plan serviceResourceModel) error {
	haReplicas := plan.HAReplicas.ValueInt64()
	syncReplicas := plan.SyncReplicas.ValueInt64()

	if !plan.EnableHAReplica.IsNull() && !plan.EnableHAReplica.ValueBool() && haReplicas > 0 {
		return errors.New(errHAFieldConflict)
	}

	if !plan.EnableHAReplica.IsNull() && plan.EnableHAReplica.ValueBool() && haReplicas == 0 {
		return errors.New(errHAFieldConflict2)
	}

	if syncReplicas == 1 && haReplicas != 2 {
		return errors.New(errSyncReplicaInvalidConfig)
	}

	return nil
}

func (r *serviceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	tflog.Trace(ctx, "ServiceResource.Create")
	var plan serviceResourceModel

	// Read Terraform plan data into the model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)

	if resp.Diagnostics.HasError() {
		return
	}

	if err := validateHAConfiguration(plan); err != nil {
		resp.Diagnostics.AddError(ErrInvalidAttribute, err.Error())
		return
	}

	// Validate read_replica_nodes is only used with read_replica_source
	if !plan.ReadReplicaNodes.IsNull() && !plan.ReadReplicaNodes.IsUnknown() && plan.ReadReplicaSource.ValueString() == "" {
		resp.Diagnostics.AddError(ErrInvalidAttribute, errReadReplicaNodesWithoutSrc)
		return
	}

	var replicaCount, syncReplicaCount int64
	if !plan.HAReplicas.IsNull() {
		// Use the new ha_replicas field
		replicaCount = plan.HAReplicas.ValueInt64()
		syncReplicaCount = plan.SyncReplicas.ValueInt64()
	} else if !plan.EnableHAReplica.IsNull() && plan.EnableHAReplica.ValueBool() {
		// Fall back to the deprecated enable_ha_replica field (default to 1 replica sync mode)
		replicaCount = 1
		syncReplicaCount = 0
	}

	request := tsClient.CreateServiceRequest{
		Name:                   plan.Name.ValueString(),
		MilliCPU:               strconv.FormatInt(plan.MilliCPU.ValueInt64(), 10),
		MemoryGB:               strconv.FormatInt(plan.MemoryGB.ValueInt64(), 10),
		RegionCode:             plan.RegionCode.ValueString(),
		ReplicaCount:           strconv.FormatInt(replicaCount, 10),
		SyncReplicaCount:       strconv.FormatInt(syncReplicaCount, 10),
		EnableConnectionPooler: plan.ConnectionPoolerEnabled.ValueBool(),
		EnvironmentTag:         plan.EnvironmentTag.ValueString(),
		ServicePlan:            servicePlanForPlatform(plan.Platform),
	}

	readReplicaSource := plan.ReadReplicaSource.ValueString()
	if readReplicaSource != "" {
		primary, err := r.client.GetService(ctx, readReplicaSource)
		if err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("unable to get primary service %s, got error: %s", readReplicaSource, err))
			return
		}
		err = r.validateCreateReadReplicaRequest(ctx, primary, plan)
		if err != nil {
			resp.Diagnostics.AddError("read replica validation error", err.Error())
			return
		}
		if request.Name == "" {
			request.Name = "replica-" + primary.Name
		}
		if request.RegionCode == "" {
			request.RegionCode = primary.RegionCode
		}
		request.ForkConfig = &tsClient.ForkConfig{
			ProjectID: primary.ProjectID,
			ServiceID: primary.ID,
			IsStandby: true,
		}
		if len(primary.Resources) > 0 {
			request.StorageGB = strconv.FormatInt(primary.Resources[0].Spec.StorageGB, 10)
		}
		// Set replica count based on read_replica_nodes (API expects nodes - 1)
		readReplicaNodes := plan.ReadReplicaNodes.ValueInt64()
		if readReplicaNodes == 0 {
			readReplicaNodes = 1 // Default to 1 node
		}
		request.ReplicaCount = strconv.FormatInt(readReplicaNodes-1, 10)
		request.SyncReplicaCount = "0" // Read replicas don't support sync replicas
	}

	if !plan.VpcID.IsNull() {
		request.VpcID = plan.VpcID.ValueInt64()
	}

	var response *tsClient.CreateServiceResponse
	var err error

	// If creating a read replica, retry on backup availability errors
	if readReplicaSource != "" {
		response, err = r.createReadReplicaWithRetry(ctx, request)
	} else {
		response, err = r.client.CreateService(ctx, request)
	}

	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to create service, got error: %s", err))
		return
	}

	// Read write-only password from config (write-only values are always null in plan/state)
	var passwordWo types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("password_wo"), &passwordWo)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Set the password to the initial password if not provided by the user
	if !passwordWo.IsNull() && passwordWo.ValueString() != "" {
		// Using write-only password: don't store password in state
		plan.Password = types.StringNull()
	} else if plan.Password.IsNull() || plan.Password.IsUnknown() {
		if readReplicaSource != "" {
			plan.Password = types.StringNull()
		} else {
			plan.Password = types.StringValue(response.InitialPassword)
		}
	}
	service, err := r.waitForServiceReadiness(ctx, response.Service.ID, plan.Timeouts)
	if err != nil {
		resp.Diagnostics.AddError(ErrCreateTimeout, fmt.Sprintf("error occurred while waiting for service deployment, got error: %s", err))
		// If we receive an error, attempt to delete the service to avoid having an orphaned instance.
		_, err = r.client.DeleteService(context.Background(), response.Service.ID)
		if err != nil {
			resp.Diagnostics.AddWarning("Error Deleting Resource", "error occurred attempting to delete the resource that timed out, please check your Timescale account to verify there is no unexpected service running from Terraform")
		}
		return
	}

	// Set the password via API if user specified one different from the initial password
	effectivePassword := ""
	if !passwordWo.IsNull() && passwordWo.ValueString() != "" {
		effectivePassword = passwordWo.ValueString()
	} else if !plan.Password.IsNull() {
		effectivePassword = plan.Password.ValueString()
	}
	if effectivePassword != "" && effectivePassword != response.InitialPassword && readReplicaSource == "" {
		err = r.client.ResetServicePassword(ctx, service.ID, effectivePassword)
		if err != nil {
			resp.Diagnostics.AddError("Setting the password failed", fmt.Sprintf("Unable to set user configured password, got error: %s", err))

			// Attempt to delete the service to avoid leaving an instance in an inconsistent state
			_, deleteErr := r.client.DeleteService(context.Background(), service.ID)
			if deleteErr != nil {
				resp.Diagnostics.AddWarning("Error Deleting Resource", fmt.Sprintf("Failed to delete service after password setting error; Remove orphaned resources from your account manually. Error: %s", deleteErr))
			}
			return
		}
	}

	// Exporters
	if !plan.MetricExporterID.IsNull() {
		err := r.client.AttachMetricExporter(ctx, service.ID, plan.MetricExporterID.ValueString())
		if err != nil {
			resp.Diagnostics.AddError(errAttachExporter, err.Error())
			return
		}
		service, err = r.client.GetService(ctx, service.ID)
		if err != nil {
			resp.Diagnostics.AddError(errAttachExporter, "unable to refresh service after attaching exporter")
			return
		}
	}

	if !plan.LogExporterID.IsNull() {
		err := r.client.AttachGenericExporter(ctx, service.ID, plan.LogExporterID.ValueString())
		if err != nil {
			resp.Diagnostics.AddError(errAttachExporter, err.Error())
			return
		}
		service, err = r.client.GetService(ctx, service.ID)
		if err != nil {
			resp.Diagnostics.AddError(errAttachExporter, "unable to refresh service after attaching exporter")
			return
		}
	}

	// Data tiering — services are created with tiering disabled. If the plan asks
	// for it enabled, toggle it on and refresh state. Toggling false on a freshly
	// created service is a no-op so we skip the call when not requested.
	if plan.DataTieringEnabled.ValueBool() {
		if err := r.client.ToggleDataTiering(ctx, service.ID, true); err != nil {
			resp.Diagnostics.AddError("Failed to enable data tiering", err.Error())
			return
		}
		service, err = r.client.GetService(ctx, service.ID)
		if err != nil {
			resp.Diagnostics.AddError("Failed to enable data tiering", "unable to refresh service after enabling data tiering")
			return
		}
	}

	// Cross-region backups
	if region := plan.BackupRegion.ValueString(); region != "" {
		if err := r.client.ToggleCrossRegionBackups(ctx, service.ID, region, true); err != nil {
			resp.Diagnostics.AddError("Failed to enable cross-region backups", err.Error())
			// Match the other Create failure paths: do not leave an orphaned service behind.
			if _, err := r.client.DeleteService(context.Background(), service.ID); err != nil {
				resp.Diagnostics.AddWarning("Error Deleting Resource", fmt.Sprintf("The service was deleted because backup_region could not be applied, but deleting it failed; remove orphaned resources from your account manually. Error: %s", err))
			} else {
				resp.Diagnostics.AddWarning("Service Deleted", "The service was deleted because backup_region could not be applied.")
			}
			return
		}
	}

	// Postgres parameters. Applied last; the catalog fetch retries because earlier
	// steps such as exporter attachment can leave the service briefly unreadable.
	if desired := knownParameterMap(plan.PostgresParameters); len(desired) > 0 {
		pdiags := r.applyPostgresParameters(ctx, service.ID, desired)
		resp.Diagnostics.Append(pdiags...)
		if pdiags.HasError() {
			// Match the other Create failure paths: do not leave an orphaned service behind.
			if _, err := r.client.DeleteService(context.Background(), service.ID); err != nil {
				resp.Diagnostics.AddWarning("Error Deleting Resource", fmt.Sprintf("The service was deleted because postgres_parameters could not be applied, but deleting it failed; remove orphaned resources from your account manually. Error: %s", err))
			} else {
				resp.Diagnostics.AddWarning("Service Deleted", "The service was deleted because postgres_parameters could not be applied.")
			}
			return
		}
	}

	resourceModel := serviceToResource(resp.Diagnostics, service, plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, resourceModel)...)
	if resp.Diagnostics.HasError() {
		tflog.Error(ctx, fmt.Sprintf("error updating terraform state %v", resp.Diagnostics.Errors()))
		return
	}
}

func (r *serviceResource) validateCreateReadReplicaRequest(ctx context.Context, primary *tsClient.Service, plan serviceResourceModel) error {
	tflog.Trace(ctx, "validateCreateReadReplicaRequest")

	if primary.ForkSpec != nil {
		return errors.New(errReplicaFromFork)
	}
	if (!plan.EnableHAReplica.IsNull() && plan.EnableHAReplica.ValueBool()) || (!plan.HAReplicas.IsNull() && plan.HAReplicas.ValueInt64() > 0) {
		return errors.New(errReplicaWithHA)
	}
	// The default compute sizes are STANDARD sizes, so a replica of a FLUID service needs them set explicitly.
	if primary.ServicePlan == "FLUID" && plan.Platform.ValueString() != PlatformFluid {
		return errors.New(errReplicaPlatform)
	}
	return nil
}

// createReadReplicaWithRetry attempts to create a read replica with retry logic for backup availability errors.
func (r *serviceResource) createReadReplicaWithRetry(ctx context.Context, request tsClient.CreateServiceRequest) (*tsClient.CreateServiceResponse, error) {
	tflog.Trace(ctx, "ServiceResource.createReadReplicaWithRetry")

	var response *tsClient.CreateServiceResponse

	err := retry.RetryContext(ctx, 10*time.Minute, func() *retry.RetryError {
		resp, err := r.client.CreateService(ctx, request)
		if err != nil {
			errMsg := err.Error()
			if strings.Contains(errMsg, "doesn't yet have any backups or snapshots available") {
				tflog.Info(ctx, "Parent service doesn't have backups yet, retrying...")
				// Retry. The parent service needs more time to create backups
				return retry.RetryableError(err)
			}
			return retry.NonRetryableError(err)
		}

		// Success
		response = resp
		return nil
	})

	if err != nil {
		return nil, err
	}

	return response, nil
}

func (r *serviceResource) waitForServiceReadiness(ctx context.Context, id string, timeouts timeouts.Value) (*tsClient.Service, error) {
	tflog.Trace(ctx, "ServiceResource.waitForServiceReadiness")

	defaultTimeout := 45 * time.Minute
	timeout, diags := timeouts.Create(ctx, defaultTimeout)
	if diags != nil && diags.HasError() {
		tflog.Error(ctx, fmt.Sprintf("found errs %v", diags.Errors()))
		return nil, fmt.Errorf("unable to get timeout from config %v", diags.Errors())
	}

	conf := retry.StateChangeConf{
		Pending:                   []string{"QUEUED", "CONFIGURING", "UNSTABLE", "PAUSING", "RESUMING"},
		Target:                    []string{"READY", "PAUSED"},
		Delay:                     30 * time.Second,
		Timeout:                   timeout,
		PollInterval:              15 * time.Second,
		NotFoundChecks:            40,
		ContinuousTargetOccurence: 1,
		Refresh: func() (result interface{}, state string, err error) {
			s, err := r.client.GetService(ctx, id)
			if err != nil {
				tflog.Error(ctx, "error polling service status", map[string]interface{}{"service_id": id, "error": err.Error()})
				return nil, "", err
			}
			tflog.Debug(ctx, "polling service status", map[string]interface{}{"service_id": id, "status": s.Status})
			return s, s.Status, nil
		},
	}
	result, err := conf.WaitForStateContext(ctx)
	if err != nil {
		tflog.Error(ctx, "service readiness wait failed", map[string]interface{}{"service_id": id, "error": err.Error()})
		return nil, err
	}
	tflog.Info(ctx, "service is ready", map[string]interface{}{"service_id": id})
	s, ok := result.(*tsClient.Service)
	if !ok {
		return nil, fmt.Errorf("unexpected type found, expected Service but got %T", result)
	}
	return s, nil
}

func (r *serviceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	tflog.Trace(ctx, "ServiceResource.Read")
	var state serviceResourceModel
	// Read Terraform prior state plan into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)

	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "Getting Service: "+state.ID.ValueString())

	service, err := r.client.GetService(ctx, state.ID.ValueString())
	if err != nil {
		// If the service was deleted out-of-band (e.g. via the Tiger Cloud
		// console), drop it from terraform state so the next plan recreates
		// it cleanly instead of failing forever.
		if errors.Is(err, tsClient.ErrServiceNotFound) {
			tflog.Warn(ctx, "Service not found, removing from state.", map[string]any{"id": state.ID.ValueString()})
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read service, got error: %s", err))
		return
	}
	resourceModel := serviceToResource(resp.Diagnostics, service, state)
	// ImportState leaves a private-state marker so this first Read adopts every user-modified
	// parameter instead of only the keys already in state. The marker is cleared below.
	marker, mdiags := req.Private.GetKey(ctx, privateKeyImportParameters)
	resp.Diagnostics.Append(mdiags...)
	imported := len(marker) > 0
	params, pdiags := r.readPostgresParameters(ctx, service, state.PostgresParameters, imported)
	resp.Diagnostics.Append(pdiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resourceModel.PostgresParameters = params
	resourceModel.BackupRegion, err = r.readBackupRegion(ctx, service.ID, state.BackupRegion)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read cross-region backups status, got error: %s", err))
		return
	}
	if imported {
		resp.Diagnostics.Append(resp.Private.SetKey(ctx, privateKeyImportParameters, nil)...)
	}
	// Save updated plan into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, resourceModel)...)
	if resp.Diagnostics.HasError() {
		tflog.Error(ctx, fmt.Sprintf("error updating terraform state %v", resp.Diagnostics.Errors()))
		return
	}
}

func (r *serviceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	tflog.Trace(ctx, "ServiceResource.Update")
	var plan, state serviceResourceModel
	// Read Terraform plan data into the model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	serviceID := state.ID.ValueString()

	// Validate HA configuration
	if err := validateHAConfiguration(plan); err != nil {
		resp.Diagnostics.AddError(ErrInvalidAttribute, err.Error())
		return
	}

	readReplicaSource := plan.ReadReplicaSource.ValueString()
	if readReplicaSource != state.ReadReplicaSource.ValueString() {
		resp.Diagnostics.AddError(ErrUpdateService, errUpdateReplicaSource)
		return
	}

	planParams := knownParameterMap(plan.PostgresParameters)
	stateParams := knownParameterMap(state.PostgresParameters)
	changedParams := changedParameterKeys(stateParams, planParams)
	if plan.Paused.ValueBool() && state.Paused.ValueBool() && len(changedParams) > 0 {
		resp.Diagnostics.AddError(ErrUpdateService, "postgres_parameters cannot be changed while the service is paused")
		return
	}

	if readReplicaSource != "" && ((!plan.EnableHAReplica.IsNull() && plan.EnableHAReplica.ValueBool()) || (!plan.HAReplicas.IsNull() && plan.HAReplicas.ValueInt64() > 0)) {
		resp.Diagnostics.AddError(ErrUpdateService, errReplicaWithHA)
		return
	}

	// Validate read_replica_nodes is only used with read_replica_source
	if !plan.ReadReplicaNodes.IsNull() && !plan.ReadReplicaNodes.IsUnknown() && readReplicaSource == "" {
		resp.Diagnostics.AddError(ErrInvalidAttribute, errReadReplicaNodesWithoutSrc)
		return
	}

	// Pausing in this apply: set parameters first, while the service still runs.
	if plan.Paused.ValueBool() && !state.Paused.ValueBool() && len(changedParams) > 0 {
		resp.Diagnostics.Append(r.applyPostgresParameters(ctx, serviceID, planParams)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}

	if plan.Paused != state.Paused {
		status := "ACTIVE"
		if plan.Paused.ValueBool() {
			status = "INACTIVE"
		}
		if _, err := r.client.ToggleService(ctx, serviceID, status); err != nil {
			resp.Diagnostics.AddError("Failed to toggle service", err.Error())
			return
		}
	}

	// Connection pooler ////////////////////////////////////////
	if plan.ConnectionPoolerEnabled != state.ConnectionPoolerEnabled {
		if err := r.client.ToggleConnectionPooler(ctx, serviceID, plan.ConnectionPoolerEnabled.ValueBool()); err != nil {
			resp.Diagnostics.AddError("Failed to toggle connection pooler", err.Error())
			return
		}
	}
	// Data tiering /////////////////////////////////////////////
	// Disabling tiering is not supported via the Tiger Cloud API (no UI button
	// for it either) — match that constraint here so the user gets a clear error
	// instead of an opaque API failure.
	if plan.DataTieringEnabled != state.DataTieringEnabled {
		if state.DataTieringEnabled.ValueBool() && !plan.DataTieringEnabled.ValueBool() {
			resp.Diagnostics.AddError(
				"Cannot disable data tiering via Terraform",
				"Disabling data tiering is not supported through the Tiger Cloud API. Contact Tiger Data support if you need to disable it.",
			)
			return
		}
		if err := r.client.ToggleDataTiering(ctx, serviceID, plan.DataTieringEnabled.ValueBool()); err != nil {
			resp.Diagnostics.AddError("Failed to toggle data tiering", err.Error())
			return
		}
	}
	if plan.EnvironmentTag != state.EnvironmentTag {
		if err := r.client.SetEnvironmentTag(ctx, serviceID, plan.EnvironmentTag.ValueString()); err != nil {
			resp.Diagnostics.AddError("Failed to set environment tag", err.Error())
			return
		}
	}

	// HA Replica ////////////////////////////////////////
	// Check if either the deprecated field or new fields have changed
	var planReplicaCount, stateReplicaCount int64
	var planSyncReplicaCount, stateSyncReplicaCount int64

	// Calculate current state replica count and sync replica count
	if !state.HAReplicas.IsNull() {
		stateReplicaCount = state.HAReplicas.ValueInt64()
		stateSyncReplicaCount = state.SyncReplicas.ValueInt64()
	} else if !state.EnableHAReplica.IsNull() && state.EnableHAReplica.ValueBool() {
		stateReplicaCount = 1
		stateSyncReplicaCount = 0
	}

	// Calculate planned replica count and sync replica count
	if !plan.HAReplicas.IsNull() {
		planReplicaCount = plan.HAReplicas.ValueInt64()
		planSyncReplicaCount = plan.SyncReplicas.ValueInt64()
	} else if !plan.EnableHAReplica.IsNull() && plan.EnableHAReplica.ValueBool() {
		planReplicaCount = 1
		planSyncReplicaCount = 0
	}

	// Update the replica count if it has changed (for non-read-replica services)
	if readReplicaSource == "" && (planReplicaCount != stateReplicaCount || planSyncReplicaCount != stateSyncReplicaCount) {
		if err := r.client.SetReplicaCount(ctx, serviceID, int(planReplicaCount), int(planSyncReplicaCount)); err != nil {
			resp.Diagnostics.AddError("Failed to update HA replicas", err.Error())
			return
		}
	}

	// Read Replica Nodes ////////////////////////////////////////
	// For read replicas, update the replica count based on read_replica_nodes
	if readReplicaSource != "" && !plan.ReadReplicaNodes.Equal(state.ReadReplicaNodes) {
		readReplicaNodes := plan.ReadReplicaNodes.ValueInt64()
		if readReplicaNodes == 0 {
			readReplicaNodes = 1 // Default to 1 node
		}
		// API expects nodes - 1
		if err := r.client.SetReplicaCount(ctx, serviceID, int(readReplicaNodes-1), 0); err != nil {
			resp.Diagnostics.AddError("Failed to update read replica nodes", err.Error())
			return
		}
	}

	// VPC ////////////////////////////////////////
	if !plan.VpcID.Equal(state.VpcID) {
		// if state.VpcId is known and different from plan.VpcId, we must detach first
		if !state.VpcID.IsNull() && !state.VpcID.IsUnknown() {
			if err := r.client.DetachServiceFromVPC(ctx, serviceID, state.VpcID.ValueInt64()); err != nil {
				resp.Diagnostics.AddError("Failed to detach service from VPC", err.Error())
				return
			}
		}
		// if plan.VpcId is known, it must be attached
		if !plan.VpcID.IsNull() && !plan.VpcID.IsUnknown() {
			if err := r.client.AttachServiceToVPC(ctx, serviceID, plan.VpcID.ValueInt64()); err != nil {
				resp.Diagnostics.AddError("Failed to attach service to VPC", err.Error())
				return
			}
		}
	}

	if !plan.Name.Equal(state.Name) {
		if err := r.client.RenameService(ctx, serviceID, plan.Name.ValueString()); err != nil {
			resp.Diagnostics.AddError("Failed to rename a service", err.Error())
			return
		}
	}

	// Exporters
	if !plan.MetricExporterID.Equal(state.MetricExporterID) {
		// Detach old and attach new
		if !state.MetricExporterID.IsNull() && !state.MetricExporterID.IsUnknown() {
			err := r.client.DetachMetricExporter(ctx, serviceID, state.MetricExporterID.ValueString())
			if err != nil {
				resp.Diagnostics.AddError(errDetachExporter, err.Error())
				return
			}
		}
		if !plan.MetricExporterID.IsNull() && !plan.MetricExporterID.IsUnknown() {
			err := r.client.AttachMetricExporter(ctx, serviceID, plan.MetricExporterID.ValueString())
			if err != nil {
				resp.Diagnostics.AddError(errAttachExporter, err.Error())
				return
			}
		}
	}

	if !plan.LogExporterID.Equal(state.LogExporterID) {
		// Detach old and attach new
		if !state.LogExporterID.IsNull() && !state.LogExporterID.IsUnknown() {
			err := r.client.DetachGenericExporter(ctx, serviceID, state.LogExporterID.ValueString())
			if err != nil {
				resp.Diagnostics.AddError(errDetachExporter, err.Error())
				return
			}
		}
		if !plan.LogExporterID.IsNull() && !plan.LogExporterID.IsUnknown() {
			err := r.client.AttachGenericExporter(ctx, serviceID, plan.LogExporterID.ValueString())
			if err != nil {
				resp.Diagnostics.AddError(errAttachExporter, err.Error())
				return
			}
		}
	}

	resizeRequested := !plan.MilliCPU.Equal(state.MilliCPU) || !plan.MemoryGB.Equal(state.MemoryGB)

	{
		const noop = "0" // Compute and storage could be resized separately. Setting value to 0 means a no-op.
		resizeConfig := tsClient.ResourceConfig{
			MilliCPU: noop,
			MemoryGB: noop,
		}

		if resizeRequested {
			resizeConfig.MilliCPU = strconv.FormatInt(plan.MilliCPU.ValueInt64(), 10)
			resizeConfig.MemoryGB = strconv.FormatInt(plan.MemoryGB.ValueInt64(), 10)
			if err := r.client.ResizeInstance(ctx, serviceID, resizeConfig); err != nil {
				resp.Diagnostics.AddError("Failed to resize an instance", err.Error())
				return
			}
		}
	}

	service, err := r.waitForServiceReadiness(ctx, serviceID, plan.Timeouts)
	if err != nil {
		resp.Diagnostics.AddError(ErrCreateTimeout, fmt.Sprintf("error occurred while waiting for service reconfiguration, got error: %s", err))
		return
	}

	// Cross-region backups. A service has one backup region, so a change removes the
	// old region first and then adds the new one.
	if !plan.BackupRegion.Equal(state.BackupRegion) {
		if old := state.BackupRegion.ValueString(); old != "" {
			if err := r.client.ToggleCrossRegionBackups(ctx, serviceID, old, false); err != nil {
				resp.Diagnostics.AddError("Failed to disable cross-region backups", err.Error())
				return
			}
		}
		if region := plan.BackupRegion.ValueString(); region != "" {
			if err := r.client.ToggleCrossRegionBackups(ctx, serviceID, region, true); err != nil {
				resp.Diagnostics.AddError("Failed to enable cross-region backups", err.Error())
				return
			}
		}
	}

	// A compute resize re-tunes several parameters, so re-apply the declared map
	// after a resize even when the map itself did not change.
	if service.Status == "READY" && len(planParams) > 0 && (resizeRequested || !plan.PostgresParameters.Equal(state.PostgresParameters)) {
		resp.Diagnostics.Append(r.applyPostgresParameters(ctx, serviceID, planParams)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}

	// Update Password
	var passwordWo types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("password_wo"), &passwordWo)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if !passwordWo.IsNull() && passwordWo.ValueString() != "" && readReplicaSource == "" {
		// Write-only password: trigger update when password_wo_version changes
		if !plan.PasswordWoVersion.Equal(state.PasswordWoVersion) {
			err := r.client.ResetServicePassword(ctx, serviceID, passwordWo.ValueString())
			if err != nil {
				resp.Diagnostics.AddError("Failed to update password", fmt.Sprintf("Unable to update password, got error: %s", err))
				return
			}
		}
	} else if !plan.Password.Equal(state.Password) && !plan.Password.IsNull() && readReplicaSource == "" {
		err := r.client.ResetServicePassword(ctx, serviceID, plan.Password.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Failed to update password", fmt.Sprintf("Unable to update password, got error: %s", err))
			return
		}
	}

	resources := serviceToResource(resp.Diagnostics, service, plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, resources)...)

	if resp.Diagnostics.HasError() {
		tflog.Error(ctx, fmt.Sprintf("error updating terraform state %v", resp.Diagnostics.Errors()))
		return
	}
}

func (r *serviceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	tflog.Trace(ctx, "ServiceResource.Delete")
	var data serviceResourceModel

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "Deleting Service: "+data.ID.ValueString())

	_, err := r.client.DeleteService(ctx, data.ID.ValueString())
	if err != nil {
		// Already gone (e.g. deleted out-of-band) is success — there's nothing
		// to clean up and terraform's Delete contract is already satisfied.
		if errors.Is(err, tsClient.ErrServiceNotFound) {
			tflog.Warn(ctx, "Service already deleted, treating as success.", map[string]any{"id": data.ID.ValueString()})
			return
		}
		resp.Diagnostics.AddError(
			"Error Deleting Timescale Service",
			"Could not delete service, unexpected error: "+err.Error(),
		)
		return
	}
}

func (r *serviceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
	// Tell the following Read to adopt every user-modified parameter.
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, privateKeyImportParameters, []byte(`{}`))...)
}

// ModifyPlan warns about parameters that stop being managed and about changes that restart the service.
func (r *serviceResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// Create and destroy plans have nothing to compare against.
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var planAttr, stateAttr types.Map
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root(postgresParametersAttr), &planAttr)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root(postgresParametersAttr), &stateAttr)...)
	if resp.Diagnostics.HasError() || planAttr.IsUnknown() {
		return
	}
	planParams := knownParameterMap(planAttr)
	stateParams := knownParameterMap(stateAttr)

	if removed := removedParameterKeysFromPlan(stateParams, planAttr); len(removed) > 0 {
		resp.Diagnostics.AddAttributeWarning(path.Root(postgresParametersAttr),
			"Postgres parameters no longer managed",
			fmt.Sprintf("These parameters will no longer be managed by Terraform: %s. Their current values remain in place on the service.", strings.Join(removed, ", ")))
	}

	changed := changedParameterKeys(stateParams, planParams)
	if len(changed) == 0 || r.client == nil {
		return
	}
	var id types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() || id.IsNull() || id.IsUnknown() || id.ValueString() == "" {
		return
	}
	catalog, err := r.fetchParameterCatalog(ctx, id.ValueString())
	if err != nil {
		// Never fail a plan over an advisory warning.
		tflog.Debug(ctx, "unable to fetch parameter catalog during plan", map[string]any{"service_id": id.ValueString(), "error": err.Error()})
		return
	}
	for _, name := range restartRequiredKeys(catalog, changed) {
		resp.Diagnostics.AddAttributeWarning(path.Root(postgresParametersAttr).AtMapKey(name),
			fmt.Sprintf("Changing postgres_parameters[%q] requires a service restart", name),
			"Applying this change will restart the service, causing roughly 30 seconds of downtime.")
	}
}

// readBackupRegion returns the service's backup region as a state value. Reading is
// best-effort while backup_region is unmanaged (null in state): a status failure must
// not break services of configurations that never use the attribute.
func (r *serviceResource) readBackupRegion(ctx context.Context, serviceID string, current types.String) (types.String, error) {
	status, err := r.client.GetCrossRegionBackupsStatus(ctx, serviceID)
	if err != nil {
		if current.IsNull() {
			tflog.Warn(ctx, "unable to read cross-region backups status, leaving backup_region unset", map[string]any{"service_id": serviceID, "error": err.Error()})
			return types.StringNull(), nil
		}
		return types.StringNull(), err
	}
	if region := status.BackupRegion(); region != "" {
		return types.StringValue(region), nil
	}
	return types.StringNull(), nil
}

func serviceToResource(diag diag.Diagnostics, s *tsClient.Service, state serviceResourceModel) serviceResourceModel {
	hasPooler := s.ServiceSpec.PoolerEnabled
	hasDataTiering := s.DataTieringSettings != nil && s.DataTieringSettings.Enabled
	replicaCount := s.Resources[0].Spec.ReplicaCount
	syncReplicaCount := s.Resources[0].Spec.SyncReplicaCount

	// Check if this is a read replica
	isReadReplica := s.ForkSpec != nil && s.ForkSpec.IsStandby

	// For read replicas, replicaCount is used for read_replica_nodes, not HA
	// For normal services, replicaCount is used for ha_replicas
	var haReplicas, readReplicaNodes types.Int64
	if isReadReplica {
		haReplicas = types.Int64Value(0)
		readReplicaNodes = types.Int64Value(replicaCount + 1)
	} else {
		haReplicas = types.Int64Value(replicaCount)
		readReplicaNodes = types.Int64Null()
	}

	model := serviceResourceModel{
		ID:                      types.StringValue(s.ID),
		Password:                state.Password,
		PasswordWo:              types.StringNull(),
		PasswordWoVersion:       state.PasswordWoVersion,
		PostgresParameters:      state.PostgresParameters,
		BackupRegion:            state.BackupRegion,
		Name:                    types.StringValue(s.Name),
		MilliCPU:                types.Int64Value(s.Resources[0].Spec.MilliCPU),
		MemoryGB:                types.Int64Value(s.Resources[0].Spec.MemoryGB),
		Username:                types.StringValue(s.ServiceSpec.Username),
		RegionCode:              types.StringValue(s.RegionCode),
		Platform:                platformFromServicePlan(s.ServicePlan),
		Timeouts:                state.Timeouts,
		HAReplicas:              haReplicas,
		SyncReplicas:            types.Int64Value(syncReplicaCount),
		Paused:                  types.BoolValue(s.Status == "PAUSED" || s.Status == "PAUSING"),
		ReadReplicaSource:       state.ReadReplicaSource,
		ReadReplicaNodes:        readReplicaNodes,
		ConnectionPoolerEnabled: types.BoolValue(hasPooler),
		DataTieringEnabled:      types.BoolValue(hasDataTiering),
		EnableHAReplica:         types.BoolNull(),
		Hostname:                types.StringNull(),
		Port:                    types.Int64Null(),
		ReplicaHostname:         types.StringNull(),
		ReplicaPort:             types.Int64Null(),
		PoolerHostname:          types.StringNull(),
		PoolerPort:              types.Int64Null(),
	}

	// If the user was using the deprecated has_ha_replica field, populate it from the API for backwards compatibility
	if !state.EnableHAReplica.IsNull() {
		if haReplicas.ValueInt64() > 0 {
			model.EnableHAReplica = types.BoolValue(true)
		} else {
			model.EnableHAReplica = types.BoolValue(false)
		}
	}

	if s.VPCEndpoint != nil {
		if vpcID, err := strconv.ParseInt(s.VPCEndpoint.VPCId, 10, 64); err != nil {
			diag.AddError("Parse Error", "could not parse vpcID")
		} else {
			model.VpcID = types.Int64Value(vpcID)
		}
	}
	if s.Metadata != nil {
		model.EnvironmentTag = types.StringValue(s.Metadata.Environment)
	} else {
		model.EnvironmentTag = types.StringNull()
	}
	if isReadReplica {
		model.ReadReplicaSource = types.StringValue(s.ForkSpec.ServiceID)
	}

	if s.Endpoints != nil {
		if s.Endpoints.Primary != nil && s.Endpoints.Primary.Host != "" {
			model.Hostname = types.StringValue(s.Endpoints.Primary.Host)
			model.Port = types.Int64Value(int64(s.Endpoints.Primary.Port))
		}

		if replicaCount > 0 && s.Endpoints.Replica != nil && s.Endpoints.Replica.Host != "" {
			model.ReplicaHostname = types.StringValue(s.Endpoints.Replica.Host)
			model.ReplicaPort = types.Int64Value(int64(s.Endpoints.Replica.Port))
		}

		if hasPooler && s.Endpoints.Pooler != nil && s.Endpoints.Pooler.Host != "" {
			model.PoolerHostname = types.StringValue(s.Endpoints.Pooler.Host)
			model.PoolerPort = types.Int64Value(int64(s.Endpoints.Pooler.Port))
		}
	}

	if s.ServiceSpec.MetricExporterUUID != nil {
		model.MetricExporterID = types.StringValue(*s.ServiceSpec.MetricExporterUUID)
	}
	if s.ServiceSpec.GenericExporterID != nil {
		model.LogExporterID = types.StringValue(*s.ServiceSpec.GenericExporterID)
	}

	return model
}
