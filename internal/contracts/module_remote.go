package contracts

const (
	NodeModulesCapability   = "module-lifecycle"
	ModuleLifecycleAction   = "module.lifecycle"
	MaxModuleArchiveBytes   = 64 << 20
	ModuleArchiveChunkBytes = 384 << 10
)

type ModuleLifecycleActionArgs struct {
	Operation   string          `json:"operation"`
	RequestHash string          `json:"request_hash"`
	Key         string          `json:"key"`
	Revision    uint64          `json:"revision,string"`
	Manifest    *ModuleManifest `json:"manifest,omitempty"`
	Signature   string          `json:"signature,omitempty"`
}

type ModuleArchiveChunk struct {
	Offset int    `json:"offset"`
	Data   []byte `json:"data"`
}
