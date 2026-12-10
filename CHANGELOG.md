## 2.18.0 (December 10, 2026)

FEATURES:
- Add the optional `backup_region` attribute to `timescale_service` to manage cross-region backups. Setting it enables cross-region backups, changing it moves them to the new region, and removing it disables them.


## 2.17.0 (December 8, 2026)

BUG FIXES:
- Keep `timescale_connector_src_postgres` compatible with an upcoming API change: the resource now sends its `service_id` when it creates the source configuration for the connector. No configuration change is needed.


## 2.16.0 (November 10, 2026)

FEATURES:
- Add the `timescale_ip_allow_list` resource to manage project IP allow lists (IPv4 addresses or CIDR blocks), optionally bound to services.


## 2.15.0 (October 20, 2026)

FEATURES:
- Add a `timeouts` block (`create`, `update`, `delete`) to `timescale_peering_connection`. Create and delete default to 20m and update to 10m, matching the previous fixed waits.

BUG FIXES:
- Fix "VPC is already being updated, try again later" errors when several `timescale_peering_connection` resources on the same `timescale_vpcs` are created or deleted in one apply. Peering create, update and delete now retry while the VPC is busy.
- Fix "Unauthorized. Invalid token provided." errors during long applies when the provider authenticates with `access_key` and `secret_key`. The provider now gets a new token from those credentials once the old one expires.


## 2.14.0 (September 3, 2026)

FEATURES:
- Add `postgres_parameters` to the `timescale_service` resource to manage Postgres and TimescaleDB configuration parameters.


## 2.13.3 (June 17, 2026)

BUG FIXES:
- Fix "Provider produced inconsistent result after apply" errors for the `replica_hostname`, `replica_port`, `pooler_hostname`, and `pooler_port` attributes of `timescale_service` when changing `vpc_id`. Attaching or detaching a Peering VPC moves the replica and pooler endpoints too, so they are now refreshed on a `vpc_id` change instead of promising stale values.


## 2.13.0 (May 8, 2026)

FEATURES:
- Add `data_tiering_enabled` attribute to the `timescale_service` resource to enable [low-cost object storage tiering](https://www.tigerdata.com/docs/learn/data-lifecycle/storage/about-storage-tiers) (Scale and Enterprise plans).


## 2.10.0 (April 2, 2026)

- Add support for read replica sets nodes.


## 2.9.0 (March 26, 2026)

- Update API domain.


## 2.8.0 (January 23, 2026)

FEATURES:
- Add Azure support.


## 2.7.0 (December 22, 2025)

FEATURES:
- Add S3 connector.


## 2.6.0 (October 28, 2025)

FEATURES:
- Make peer_cidr_blocks order insensitive.
- Fix error_message consistency issue.


## 2.5.0 (September 12, 2025)

FEATURES:
- Add ha_replicas and sync_replicas to the services resource to support all [HA modes] (https://docs.tigerdata.com/use-timescale/latest/ha-replicas/high-availability/).
- Deprecate enable_ha_replica field.


## 2.4.0 (July 30, 2025)

FEATURES:
- Add accepter_provisioned_id to peering connections.


## 2.3.0 (June 12, 2025)

FEATURES:
- Add metric exporters creation.
- Add logs exporters creation.
- Add exporter attachment support to services.


## 2.2.0 (June 4, 2025)

FEATURES:
- Add Transit Gateway peering support.


## 2.1.0 (May 27, 2025)

DEPRECATED:
- Deprecate the unused peer_cidr field from the peering connection.

FEATURES:
- Add cidr_blocks support for peering connection resource.
- Populate peering connection ID in all resources and data sources.
- Peering connection import now is done using `peering_connection_id,timescale_vpc_id` format.


## 2.0.0 (May 19, 2025)

This major version increase is primarily due to substantial internal refactoring and architectural improvements.

**Upgrade Guidance:**

* **Expected Straightforward Upgrade:** For most users, upgrading from version 1.x.x to 2.0.0 is expected to be straightforward with no immediate configuration changes required in your Terraform files.
* **Internal Changes:** While the external behavior and resource interfaces remain compatible, the underlying codebase has undergone significant enhancements. These changes aim to improve performance, maintainability, and prepare for future features.
* **Recommendation for Testing:** We **strongly recommend** that all users first test this new version in a non-production (development or staging) environment. This will help ensure that the provider behaves as expected with your specific configurations and infrastructure before deploying to production.

FEATURES:
- Now a peering connection can be requested and accepted in a single `terraform apply`.