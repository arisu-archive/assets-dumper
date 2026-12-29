package provider

import "time"

// GlobalVersionCheckResponse models the Nexon patch version-check API response.
type GlobalVersionCheckResponse struct {
	APIVersion         string      `json:"api_version"`
	Language           string      `json:"language"`
	LatestBuildNumber  string      `json:"latest_build_number"`
	LatestBuildVersion string      `json:"latest_build_version"`
	MarketGameID       string      `json:"market_game_id"`
	MinBuildNumber     string      `json:"min_build_number"`
	MinBuildVersion    string      `json:"min_build_version"`
	Patch              GlobalPatch `json:"patch"`
}

// GlobalPatch holds the active patch version, full manifest URL, and differential manifest maps.
type GlobalPatch struct {
	BdiffPath    []map[string]string `json:"bdiff_path"`
	PatchVersion int64               `json:"patch_version"`
	ResourcePath string              `json:"resource_path"`
}

// GlobalResourceData models a Global full or differential resource manifest JSON file.
type GlobalResourceData struct {
	ID                  int64                   `json:"id"`
	MarketGameID        string                  `json:"market_game_id"`
	BuildID             []int64                 `json:"build_id"`
	PatchVersion        int64                   `json:"patch_version"`
	Name                string                  `json:"name"`
	PatchState          string                  `json:"patch_state"`
	SecurityChecked     bool                    `json:"security_checked"`
	MultiLanguage       bool                    `json:"multi_language"`
	MultiTextureEncode  bool                    `json:"multi_texture_encode"`
	MultiTextureQuality bool                    `json:"multi_texture_quality"`
	Description         string                  `json:"description"`
	Register            string                  `json:"register"`
	RegisterDate        time.Time               `json:"register_date"`
	Updater             string                  `json:"updater"`
	UpdateDate          time.Time               `json:"update_date"`
	Compress            bool                    `json:"compress"`
	Size                int64                   `json:"size"`
	Count               int64                   `json:"count"`
	UseMultiResource    bool                    `json:"use_multi_resource"`
	Category            GlobalCategory          `json:"category"`
	CategoryMapping     []GlobalCategoryMapping `json:"category_mapping"`
	Resources           []GlobalResource        `json:"resources"`
}

// GlobalCategory describes grouping metadata in GlobalResourceData.
type GlobalCategory struct {
	Lang                any      `json:"lang"`
	TextureEncodeType   any      `json:"texture_encode_type"`
	TextureQualityLevel any      `json:"texture_quality_level"`
	Group               []string `json:"group"`
}

// GlobalCategoryMapping maps a resource group to paths.
type GlobalCategoryMapping struct {
	Group string   `json:"group"`
	Paths []string `json:"paths"`
}

// GlobalResource models a single downloadable entry inside GlobalResourceData.
type GlobalResource struct {
	Group        string `json:"group"`
	ResourcePath string `json:"resource_path"`
	ResourceSize int64  `json:"resource_size"`
	ResourceHash string `json:"resource_hash"`
}
