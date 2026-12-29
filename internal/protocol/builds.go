package protocol

// The three host ops behind building a user's own app (#727,
// BRAIN_HOST_PROTOCOL.md # Building a user's app). The brain runs the builder
// container itself; these do only what needs the host. A host-agent with no
// build support answers all three with 404 "builds-unsupported".
const (
	BuildCopyPath   = "/v1/builds/copy"
	BuildStartPath  = "/v1/builds/start"
	BuildFinishPath = "/v1/builds/finish"
)

// BuildCopyRequest copies a folder in a user's home for one build. Path is
// relative to the home, under the rules of PinFolderRequest. BuildID is made by
// the brain: lower-case letters, digits and dashes.
type BuildCopyRequest struct {
	BuildID  string `json:"build_id"`
	Username string `json:"username"`
	Path     string `json:"path"`
}

// BuildCopyResponse says where the copy is on the host. The brain mounts Dir
// into the builder and deletes it when the build has ended.
//
// Errors: 404 "unknown-user", 400 "bad-path", 409 "not-a-directory", 413
// "too-big" over the size or file limit, 507 "no-space".
type BuildCopyResponse struct {
	Dir   string `json:"dir"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
}

// BuildStartRequest gets the host ready for one build. UserID names whose cache
// the build may use: a different user than last time, or EmptyCache, starts with
// an empty one.
type BuildStartRequest struct {
	BuildID    string `json:"build_id"`
	UserID     string `json:"user_id"`
	EmptyCache bool   `json:"empty_cache,omitempty"`
}

// BuildStartResponse is what the brain runs the builder with. The AppArmor
// profile comes from here because host-agent is the one that checked it is
// loaded; the brain has no default for it.
//
// Errors: 409 "busy" while another build runs, 503 "sandbox-not-ready" when a
// layer of the sandbox is not loaded, 507 "no-space" with NeedBytes and
// FreeBytes in a BuildNoSpace body.
type BuildStartResponse struct {
	StateDir        string `json:"state_dir"`
	CgroupParent    string `json:"cgroup_parent"`
	AppArmorProfile string `json:"apparmor_profile"`
}

// BuildNoSpace is the body of a 507 answer.
type BuildNoSpace struct {
	Error
	NeedBytes int64 `json:"need_bytes"`
	FreeBytes int64 `json:"free_bytes"`
}

// BuildFinishRequest ends a build. It is safe to send twice, and for a build
// that never started.
type BuildFinishRequest struct {
	BuildID string `json:"build_id"`
}

// BuildFinishResponse: OutOfMemory is true when the kernel killed something in
// the build for memory.
type BuildFinishResponse struct {
	OutOfMemory bool `json:"out_of_memory"`
}
