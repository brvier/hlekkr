// Package brand holds the project name and every identifier derived from it,
// so that renaming the project touches a single file (SPEC.md §0, D1).
package brand

// Name is the project name, lowercase.
const Name = "hlekkr"

// DisplayName is the user-facing project name.
const DisplayName = "Hlekkr"

// Version is set at link time (-X hlekkr/core/brand.Version=...).
var Version = "dev"

const (
	// Daemon and CLI binary names.
	DaemonName = Name + "d"
	CLIName    = Name + "ctl"

	// ReservedDir is the directory reserved inside every synced folder
	// (trash, temporary files, mount marker). Never synchronized.
	ReservedDir = "." + Name

	// MountMarker is the file at the root of a synced folder whose presence
	// proves the folder's storage is mounted (SPEC.md §8).
	MountMarker = ReservedDir + "/folder-marker"

	// URLScheme is the scheme of pairing payloads (SPEC.md §5).
	URLScheme = Name

	// MDNSService is the DNS-SD service type announced on the LAN.
	MDNSService = "_" + Name + "._tcp"

	// SocketName is the local API socket file name in $XDG_RUNTIME_DIR.
	SocketName = Name + ".sock"

	// DefaultPort is the default TCP listening port.
	DefaultPort = 22100

	// ConflictMarker separates a file's base name from its conflict suffix.
	ConflictMarker = ".conflict-"
)

// Cryptographic labels (docs/CRYPTO.md). Changing any of them breaks
// compatibility with existing peers, keys and stored data.
const (
	PreambleLabel       = Name + "-preamble-v1"
	AuthExporterLabel   = "EXPORTER-" + Name + "-auth-v1"
	AuthSignaturePrefix = Name + "-auth-v1"
	StatementContext    = Name + "-statement-v1"
	IdentityFileHeader  = Name + "-identity-v1\n"
	FolderKDFSalt       = Name + "-folder-v1"
	BlockAD             = Name + "-block-v1"
	RecoveryPrefix      = Name + "-recovery-v1"
)
