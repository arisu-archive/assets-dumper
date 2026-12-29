package provider

const (
	// GlobalAPKTemplateURL is the default download template for the Global Android package.
	GlobalAPKTemplateURL = "https://ba.pokeguy.dev/com.nexon.bluearchive/%s/output.xapk"
	// GlobalGetVersionURL is the default endpoint returning the latest Global build version.
	GlobalGetVersionURL = "https://ba.pokeguy.dev/com.nexon.bluearchive/version.txt"
	// GlobalVersionCheckURL is the default Nexon patch version-check endpoint.
	GlobalVersionCheckURL = "https://api-patch.nexon.com/patch/v1.1/version-check"

	globalAppBundleID         = "com.nexon.bluearchive"
	globalMarketCodePlayStore = "playstore"
	globalSDKVersion          = "239"
	globalDefaultPatchVersion = 0
	globalDefaultCountry      = "US"
	globalDefaultLanguage     = "en"
	globalDefaultUserAgent    = "Dalvik/2.1.0 (Linux; U; Android 14; Pixel 7 Build/TP1A.221005.003)"
)

// GlobalEndpoints configures the remote URLs queried by a GlobalClient.
// Empty fields fall back to DefaultGlobalEndpoints.
type GlobalEndpoints struct {
	APKTemplateURL  string
	GetVersionURL   string
	VersionCheckURL string
}

// DefaultGlobalEndpoints returns the production Global endpoints.
func DefaultGlobalEndpoints() GlobalEndpoints {
	return GlobalEndpoints{
		APKTemplateURL:  GlobalAPKTemplateURL,
		GetVersionURL:   GlobalGetVersionURL,
		VersionCheckURL: GlobalVersionCheckURL,
	}
}

func (e GlobalEndpoints) withDefaults() GlobalEndpoints {
	defaults := DefaultGlobalEndpoints()
	if e.APKTemplateURL == "" {
		e.APKTemplateURL = defaults.APKTemplateURL
	}
	if e.GetVersionURL == "" {
		e.GetVersionURL = defaults.GetVersionURL
	}
	if e.VersionCheckURL == "" {
		e.VersionCheckURL = defaults.VersionCheckURL
	}
	return e
}
