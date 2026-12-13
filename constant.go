package config

import "time"

// Watch timing
const (
	MinPollInterval      = 100 * time.Millisecond
	DefaultDebounce      = 500 * time.Millisecond
	DefaultPollInterval  = time.Second
	DefaultReloadTimeout = 5 * time.Second
)

// Text lengths refused before an address, network or URL is parsed
const (
	MaxIPv6Length = 45
	MaxCIDRLength = 49
	MaxURLLength  = 2048
	MinPortNumber = 1
	MaxPortNumber = 65535
)

// DirPermissions is the mode of the directories Save creates
const DirPermissions = 0755

// Watch event types
const (
	EventFileDeleted        = "file_deleted"
	EventPermissionsChanged = "permissions_changed"
	EventReloadError        = "reload_error"
	EventReloadTimeout      = "reload_timeout"
	EventPrecedenceChanged  = "precedence"
)

// Channel and resource limits
const (
	DefaultMaxWatchers = 100
	WatchChannelBuffer = 10
	MaxValueSize       = 1 << 20  // bytes of one string value
	DefaultMaxFileSize = 10 << 20 // bytes of a file read or saved, unless SecurityOptions set others
)

// Unspecified addresses the IP validators accept
const (
	IPv4Any = "0.0.0.0"
	IPv6Any = "::"
)

// File discovery defaults: the extensions tried, and the system directories
// searched on the Unix-likes, each for a directory of the file's name
var (
	DefaultConfigExtensions = []string{".toml", ".conf", ".config"}
	XDGSystemPaths          = []string{"/usr/local/etc", "/etc"}
)
