// Package model defines DeBrowser's core data types. It contains no
// behaviour and no dependencies, so every layer (store, service,
// future UI bindings) can share the same shapes.
package model

// InstanceStatus is the persisted lifecycle state of a browser
// instance. Live runtime state belongs to the Stage 3 instance
// manager; this is the durable record it writes.
type InstanceStatus string

const (
	StatusStopped  InstanceStatus = "stopped"
	StatusStarting InstanceStatus = "starting"
	StatusRunning  InstanceStatus = "running"
	StatusStopping InstanceStatus = "stopping"
	StatusError    InstanceStatus = "error"
	// StatusUnknown means a previously launched process could not
	// be confirmed as this instance's browser (or confirmed not
	// to be) during startup reconciliation. It is an EFFECTIVE
	// state only — never written to the database (whose status
	// vocabulary is stopped/running/error): it is derived from a
	// persisted "running" row plus an instance_runtime record
	// whose process could not be verified, and held in memory by
	// the runtime manager. It is a safe hold: the instance is
	// neither treated as closed nor acted on until the situation
	// resolves (at the latest, the next reconciliation).
	StatusUnknown InstanceStatus = "unknown"
)

// InstanceRuntime is the durable identity record of one launched
// browser main process (Stage 9B). A PID alone can be recycled by
// the OS, so re-identification after a DeBrowser restart verifies
// PID + process creation time + executable path + the exact
// --user-data-dir command-line argument together. The record
// never contains browser profile content.
type InstanceRuntime struct {
	InstanceID       string `json:"instanceId"`
	PID              int    `json:"pid"`
	ProcessCreatedAt int64  `json:"processCreatedAt"`
	Platform         string `json:"platform"`
	ExecutablePath   string `json:"executablePath"`
	UserDataDir      string `json:"userDataDir"`
	StartedAt        string `json:"startedAt"`
}

// ProfileDirInfo describes one instance file (a directory directly
// under data/profiles) that is not bound to any instance and is
// safe to offer for selection: it exists, is a directory, and is
// not in use by a running instance.
type ProfileDirInfo struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Instance is the metadata of one browser instance (one isolated
// Chromium profile). The profile contents live on disk under
// UserDataDir and are never stored in SQLite.
type Instance struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	KernelID      string `json:"kernelId"`
	KernelName    string `json:"kernelName"`
	KernelVersion string `json:"kernelVersion"`
	// KernelExecutablePath is not a database column: the service
	// resolves it live from the external_browsers registration that
	// KernelID references, so a registration path change is always
	// reflected. Empty when the instance has no associated
	// registration (or the registration no longer exists).
	KernelExecutablePath string         `json:"kernelExecutablePath"`
	UserDataDir          string         `json:"userDataDir"`
	Status               InstanceStatus `json:"status"`
	StartURL             string         `json:"startUrl"`
	SortOrder            int            `json:"sortOrder"`
	CreatedAt            string         `json:"createdAt"`
	UpdatedAt            string         `json:"updatedAt"`
}

// ExternalBrowser is a browser the user added by hand (Stage 9A):
// a PURE PATH REGISTRATION. The user picks a program executable
// in the file picker and DeBrowser stores only the chosen path
// and a display name derived from the file name. DeBrowser
// performs NO identity, version, signature or publisher check on
// the chosen file, never launches it in this stage, and never
// copies, moves, modifies or deletes it; removing the
// registration deletes only this record.
type ExternalBrowser struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	ExecutablePath string `json:"executablePath"`
	CreatedAt      string `json:"createdAt"`
	UpdatedAt      string `json:"updatedAt"`
}

// BookmarkNode is one node of the DeBrowser bookmark library
// (Stage 9C): a folder or a bookmark in a tree with a stable
// per-level order. A nil ParentID places the node at the library
// root. The library is DeBrowser's own resource data; the actual
// bookmarks inside browser profiles live in each profile's
// Chromium Bookmarks file and are never mirrored here.
type BookmarkNode struct {
	ID        string  `json:"id"`
	Kind      string  `json:"kind"` // "bookmark" or "folder"
	Name      string  `json:"name"`
	URL       string  `json:"url"`
	ParentID  *string `json:"parentId,omitempty"`
	SortOrder int     `json:"sortOrder"`
	CreatedAt string  `json:"createdAt"`
	UpdatedAt string  `json:"updatedAt"`
}

// Bookmark kind values for BookmarkNode.Kind.
const (
	BookmarkKindBookmark = "bookmark"
	BookmarkKindFolder   = "folder"
)

// --- Proxy module (redesign) ---
//
// The types below are the complete data model of the proxy module.

// ProxySource kinds: how a configuration source was imported.
const (
	ProxySourceKindSubscription = "subscription"
	ProxySourceKindFile         = "file"
)

// ProxySource is one imported configuration source: a
// subscription or a local file. A subscription's URL is never
// part of this record — it lives in the credential vault and
// SecretRef is the opaque reference to it (never serialized).
// A file source's FileName names DeBrowser's own copy of the
// imported file under data/mihomo/sources/.
type ProxySource struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"` // ProxySourceKindSubscription | ProxySourceKindFile
	SecretRef string `json:"-"`
	FileName  string `json:"-"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

// ProxyNode is one proxy node parsed out of a source. Its full
// definition is kept verbatim as JSON (ConfigJSON) so the core
// configuration can be generated from the database alone. The
// row is the node's identity: nodes with the same name from
// different sources are different nodes.
type ProxyNode struct {
	ID         string `json:"id"`
	SourceID   string `json:"sourceId"`
	Name       string `json:"name"`
	ConfigJSON string `json:"-"`
	CreatedAt  string `json:"createdAt"`
}

// InstanceProxyBinding is THE one authoritative binding of a
// browser instance to a proxy node, shared by the proxy page
// and the instance pages. ListenPort is allocated when the
// binding is created and kept for its lifetime: it is the
// loopback port of the core listener that serves exactly this
// instance through its bound node.
type InstanceProxyBinding struct {
	InstanceID string `json:"instanceId"`
	NodeID     string `json:"nodeId"`
	ListenPort int    `json:"listenPort"`
	CreatedAt  string `json:"createdAt"`
	UpdatedAt  string `json:"updatedAt"`
}
