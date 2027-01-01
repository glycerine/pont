//go:build synctest && pont

package rpc_hybrid

import (
	"testing/synctest"
)

func bgid() uint64 {
	return synctest.Bgid()
}
