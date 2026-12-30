package config

import (
	"net/url"
	"strings"
)

const (
	StorageProviderAWS     = "aws"
	StorageProviderRailway = "railway"

	StorageURLStyleVirtual = "virtual"
	StorageURLStylePath    = "path"

	// MediaRoutePath is the public backend route that redirects to short-lived
	// signed bucket URLs when STORAGE_PROVIDER=railway.
	MediaRoutePath = "/api/v1/media"
)

// StorageCheck reports whether the selected product-image storage provider is
// completely configured. Detail never includes credential values.
func StorageCheck(c *Config) (bool, string) {
	switch c.StorageProvider {
	case StorageProviderAWS:
		ready := c.S3Bucket != "" && c.S3Region != "" && validHTTPSOrigin(c.S3PublicBaseURL, false) &&
			c.AWSAccessKeyID != "" && c.AWSSecretAccessKey != ""
		return ready, "STORAGE_PROVIDER=aws requires S3_BUCKET, S3_REGION, AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and an HTTPS CDN S3_PUBLIC_BASE_URL"
	case StorageProviderRailway:
		ready := c.StorageBucket != "" && c.StorageRegion != "" && c.StorageAccessKeyID != "" && c.StorageSecretAccessKey != "" &&
			validHTTPSOrigin(c.StorageEndpoint, true) &&
			(c.StorageURLStyle == StorageURLStyleVirtual || c.StorageURLStyle == StorageURLStylePath) &&
			ValidRailwayMediaBaseURL(c.S3PublicBaseURL)
		return ready, "STORAGE_PROVIDER=railway requires STORAGE_BUCKET, STORAGE_ENDPOINT (HTTPS origin), STORAGE_REGION, STORAGE_ACCESS_KEY_ID, STORAGE_SECRET_ACCESS_KEY, STORAGE_URL_STYLE (virtual or path) and S3_PUBLIC_BASE_URL ending in " + MediaRoutePath
	default:
		return false, "STORAGE_PROVIDER must be aws or railway"
	}
}

// ValidRailwayMediaBaseURL accepts only an HTTPS URL whose path is exactly the
// backend media route, so stored image URLs always resolve through the redirect.
func ValidRailwayMediaBaseURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	return strings.TrimRight(parsed.Path, "/") == MediaRoutePath
}

// validHTTPSOrigin accepts an HTTPS URL without credentials, query or fragment.
// When originOnly is true, a path other than "/" is rejected.
func validHTTPSOrigin(raw string, originOnly bool) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	return !originOnly || parsed.Path == "" || parsed.Path == "/"
}
