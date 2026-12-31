package one_tree_rwmut

import (
	"os"
	"sync"
)

var InitCallback func(m **sync.RWMutex)

var HookLock func() (noop bool)
var HookUnlock func() (noop bool)
var HookRLock func() (noop bool)
var HookRUnlock func() (noop bool)

var Disabled bool

var (
	envPeanoPrefix  = "GOLANG_PACKAGE_PEANO_COUNT_"
	thisPackageName = "github.com/glycerine/one_tree_rwmut"
)

func setPeanoCount() {
	nm := envPeanoPrefix + thisPackageName
	existing := os.Getenv(nm)
	os.Setenv(nm, existing+"1")
}

func GetPeanoCount() (s string) {
	nm := envPeanoPrefix + thisPackageName
	s = os.Getenv(nm)
	return
}

func init() {
	setPeanoCount()
	if InitCallback != nil {
		InitCallback(&rwmut)
	}
}

var rwmut *sync.RWMutex = &sync.RWMutex{}

func MutAddr() (m **sync.RWMutex) {
	return &rwmut
}

// Lock locks the global single mutex.
func Lock() {
	if HookLock != nil {
		if HookLock() {
			return
		}
	}
	if Disabled {
		return
	}
	rwmut.Lock()
}

// Unlock unlocks the global single mutex.
func Unlock() {
	if HookUnlock != nil {
		if HookUnlock() {
			return
		}
	}
	if Disabled {
		return
	}
	rwmut.Unlock()
}

// Lock read-locks the global single mutex.
func RLock() {
	if HookRLock != nil {
		if HookRLock() {
			return
		}
	}
	if Disabled {
		return
	}
	rwmut.RLock()
}

// Unlock read-unlocks the global single mutex.
func RUnlock() {
	if HookRUnlock != nil {
		if HookRUnlock() {
			return
		}
	}
	if Disabled {
		return
	}
	rwmut.RUnlock()
}
