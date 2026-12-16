package provider

import "strings"

// isNotSupportedRegion checks if the given region is supported.
// Returns false for Azure regions (prefixed with "az-").
func isNotSupportedRegion(region string) bool {
	return strings.HasPrefix(region, "az-")
}

// ErrUnsupportedRegion is the error message format for unsupported regions.
const ErrUnsupportedRegion = "region %s not supported"

// isGCPRegion reports whether the region is a GCP region, such as gcp-europe-west1.
func isGCPRegion(region string) bool {
	return strings.HasPrefix(region, "gcp-")
}

// ErrGCPNoVPC is the error message format for VPC resources in GCP regions.
// GCP uses Private Service Connect instead of VPC peering.
const ErrGCPNoVPC = "region %s is a GCP region: VPCs and VPC peering are not available on GCP"
