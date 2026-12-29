package provider

const (
	// JapanAPKTemplateURL is the default download template for the Japan Android package.
	JapanAPKTemplateURL = "https://ba.pokeguy.dev/com.YostarJP.BlueArchive/%s/output.xapk"
	// JapanGetAssetsVersionURL is the default endpoint returning Japan GameMainConfig.json for a version.
	JapanGetAssetsVersionURL = "https://ba.pokeguy.dev/com.YostarJP.BlueArchive/%s/GameMainConfig.json"
	// JapanGetClientVersionURL is the default endpoint returning the latest Japan build version.
	JapanGetClientVersionURL = "https://ba.pokeguy.dev/com.YostarJP.BlueArchive/version.txt"
	// JapanAddressablesCatalogURLRoot is the default CDN root template for pinned Japan patches.
	JapanAddressablesCatalogURLRoot = "https://prod-clientpatch.bluearchiveyostar.com/%s"
)

// JapanEndpoints configures the remote URLs queried by a JapanClient.
// Empty fields fall back to DefaultJapanEndpoints.
type JapanEndpoints struct {
	APKTemplateURL             string
	GetAssetsVersionURL        string
	GetClientVersionURL        string
	AddressablesCatalogURLRoot string
}

// DefaultJapanEndpoints returns the production Japan endpoints.
func DefaultJapanEndpoints() JapanEndpoints {
	return JapanEndpoints{
		APKTemplateURL:             JapanAPKTemplateURL,
		GetAssetsVersionURL:        JapanGetAssetsVersionURL,
		GetClientVersionURL:        JapanGetClientVersionURL,
		AddressablesCatalogURLRoot: JapanAddressablesCatalogURLRoot,
	}
}

func (e JapanEndpoints) withDefaults() JapanEndpoints {
	defaults := DefaultJapanEndpoints()
	if e.APKTemplateURL == "" {
		e.APKTemplateURL = defaults.APKTemplateURL
	}
	if e.GetAssetsVersionURL == "" {
		e.GetAssetsVersionURL = defaults.GetAssetsVersionURL
	}
	if e.GetClientVersionURL == "" {
		e.GetClientVersionURL = defaults.GetClientVersionURL
	}
	if e.AddressablesCatalogURLRoot == "" {
		e.AddressablesCatalogURLRoot = defaults.AddressablesCatalogURLRoot
	}
	return e
}
