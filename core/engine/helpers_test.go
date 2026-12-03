package engine

import (
	"time"

	"hlekkr/core/protocol/pb"
)

type pbFile struct {
	name  string
	mtime time.Time
	by    uint64
}

func (p pbFile) info() *pb.FileInfo {
	return &pb.FileInfo{Name: p.name, ModifiedNs: p.mtime.UnixNano(), ModifiedBy: p.by}
}
