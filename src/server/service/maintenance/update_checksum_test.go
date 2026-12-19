package maintenance

import "testing"

func TestChecksumAssetURLsUsesPublishedManifestName(t *testing.T) {
	assetName, checksumURL, err := checksumAssetURLs("https://example.invalid/releases/v1.2.3/vidveil-linux-amd64")
	if err != nil {
		t.Fatalf("checksumAssetURLs: %v", err)
	}
	if assetName != "vidveil-linux-amd64" {
		t.Fatalf("asset name = %q, want vidveil-linux-amd64", assetName)
	}
	if checksumURL != "https://example.invalid/releases/v1.2.3/sha256.txt" {
		t.Fatalf("checksum URL = %q, want published sha256.txt manifest", checksumURL)
	}
}
