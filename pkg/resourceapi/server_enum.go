package resourceapi

// Server identifies a Blue Archive service region.
type Server string

const (
	// ServerUnknown represents an unrecognized or unset server region.
	ServerUnknown Server = "unknown"
	// ServerGlobal represents the Global service region.
	ServerGlobal Server = "global"
	// ServerJapan represents the Japan service region.
	ServerJapan Server = "japan"
)

// GetServer parses a server name or shorthand alias into a Server value.
func GetServer(server string) Server {
	switch server {
	case "g", "gl", "global":
		return ServerGlobal
	case "j", "jp", "japan":
		return ServerJapan
	default:
		return ServerUnknown
	}
}

// IsValid reports whether s is a supported service region.
func (s Server) IsValid() bool {
	return s == ServerGlobal || s == ServerJapan
}
