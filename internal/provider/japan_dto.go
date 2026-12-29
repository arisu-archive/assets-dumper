package provider

// JapanVersionCheckResponse models the Yostar server info JSON response.
type JapanVersionCheckResponse struct {
	ConnectionGroups []JapanConnectionGroup `json:"ConnectionGroups"`
}

// JapanConnectionGroup describes a Japan server connection group entry.
type JapanConnectionGroup struct {
	APIURL                     string                         `json:"ApiUrl"`
	BundleVersion              string                         `json:"BundleVersion"`
	CustomerServiceURL         string                         `json:"CustomerServiceUrl"`
	GatewayURL                 string                         `json:"GatewayUrl"`
	IsProductionAddressables   bool                           `json:"IsProductionAddressables"`
	KibanaLogURL               string                         `json:"KibanaLogUrl"`
	ManagementDataURL          string                         `json:"ManagementDataUrl"`
	Name                       string                         `json:"Name"`
	OverrideConnectionGroups   []JapanOverrideConnectionGroup `json:"OverrideConnectionGroups"`
	ProhibitedWordBlackListURI string                         `json:"ProhibitedWordBlackListUri"`
	ProhibitedWordWhiteListURI string                         `json:"ProhibitedWordWhiteListUri"`
}

// JapanOverrideConnectionGroup contains the active addressables CDN root URL.
type JapanOverrideConnectionGroup struct {
	AddressablesCatalogURLRoot string `json:"AddressablesCatalogUrlRoot"`
	Name                       string `json:"Name"`
}

// JapanServerInfoData models GameMainConfig.json published per Japan build version.
type JapanServerInfoData struct {
	SkipTutorial           string `json:"SkipTutorial"`
	ServerInfoDataURL      string `json:"ServerInfoDataUrl"`
	Language               string `json:"Language"`
	DefaultConnectionGroup string `json:"DefaultConnectionGroup"`
}
