// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package runtime_test

import (
	"internal/testenv"
	"os"
	"reflect"
	"runtime"
	"testing"
	"testing/synctest"
)

//go:noinline
func receiveDeleted(c chan [4]int) ([4]int, bool) {
	v, ok := <-c
	return v, ok
}

func TestDeleteChanZero(t *testing.T) {
	c := make(chan [4]int, 1)
	c <- [4]int{1, 2, 3, 4}
	receiveDeleted(c) // prime the same receive slot
	delete(c)
	if v, ok := receiveDeleted(c); ok || v != [4]int{} {
		t.Fatalf("receive = %v, %v", v, ok)
	}
}

func TestDeleteChanParked(t *testing.T) {
	for _, send := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			c := make(chan int)
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer func() {
					if p := recover(); p != nil {
						t.Errorf("panic: %v", p)
					}
				}()
				if send {
					c <- 9
				} else if v, ok := <-c; ok || v != 0 {
					t.Errorf("receive = %d, %v", v, ok)
				}
			}()
			synctest.Wait()
			delete(c)
			synctest.Wait()
			select {
			case <-done:
			default:
				t.Errorf("still parked after delete (send=%v)", send)
				close(c)
				<-done
			}
		})
	}
}

func TestDeleteChanSelect(t *testing.T) {
	for _, closed := range []bool{false, true} {
		c := make(chan int, 1)
		c <- 7
		if closed {
			close(c)
		}
		delete(c)
		delete(c)
		clear(c)
		c <- 42
		if x, ok := reflect.ValueOf(c).Recv(); ok || !x.IsValid() || x.Int() != 0 {
			t.Fatalf("reflect receive = %v, %v", x, ok)
		}
		if len(c) != 0 || cap(c) != 0 {
			t.Fatal("buffer still visible")
		}
		select {
		case c <- 8:
			t.Error("deleted send selected")
		default:
		}
		select {
		case <-c:
			t.Error("deleted receive selected")
		default:
		}
		select {
		case c <- 8:
			t.Error("deleted send selected in multi-case select")
		case <-c:
			t.Error("deleted receive selected in multi-case select")
		default:
		}
		v := reflect.ValueOf(c)
		if v.TrySend(reflect.ValueOf(8)) {
			t.Error("TrySend succeeded")
		}
		if x, ok := v.TryRecv(); ok || x.IsValid() {
			t.Error("TryRecv selected deleted channel")
		}
		i, _, _ := reflect.Select([]reflect.SelectCase{{Dir: reflect.SelectRecv, Chan: v}, {Dir: reflect.SelectSend, Chan: v, Send: reflect.ValueOf(8)}, {Dir: reflect.SelectDefault}})
		if i != 2 {
			t.Errorf("reflect.Select chose %d", i)
		}
	}
}

func TestDeleteChanParkedSelect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := make(chan int)
		other := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			select {
			case <-c:
				t.Error("deleted receive won")
			case c <- 1:
				t.Error("deleted send won")
			case <-other:
			}
		}()
		synctest.Wait()
		delete(c)
		runtime.GC()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("delete selected a case")
		default:
		}
		close(other)
		<-done
	})
}

func TestDeleteChanLiveSingleSelect(t *testing.T) {
	c := make(chan int, 1)
	select {
	case c <- 42:
	}
	select {
	case v, ok := <-c:
		if v != 42 || !ok {
			t.Fatalf("live receive = %v, %v", v, ok)
		}
	}
	close(c)
	select {
	case v, ok := <-c:
		if v != 0 || ok {
			t.Fatalf("closed receive = %v, %v", v, ok)
		}
	}
}

func TestDeleteChanClose(t *testing.T) {
	c := make(chan int)
	close(c)
	defer func() {
		if recover() == nil {
			t.Error("send on closed channel did not panic")
		}
	}()
	c <- 1
}

// A single communication with no default must still behave like select.
// Use a subprocess because these goroutines should stay blocked forever.
func TestDeleteChanSingleSelect(t *testing.T) {
	if os.Getenv("GO_DELETE_SELECT_CHILD") != "1" {
		testenv.MustHaveExec(t)
		cmd := testenv.Command(t, os.Args[0], "-test.run=^TestDeleteChanSingleSelect$", "-test.timeout=4s")
		cmd.Env = append(os.Environ(), "GO_DELETE_SELECT_CHILD=1", "GO_DSIM_SEED=42", "GOMAXPROCS=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("child failed: %v\n%s", err, out)
		}
		return
	}
	for _, before := range []bool{true, false} {
		for _, send := range []bool{true, false} {
			c := make(chan int)
			if before {
				delete(c)
			}
			done := make(chan struct{})
			go func() {
				if send {
					select {
					case c <- 1:
					}
				} else {
					select {
					case <-c:
					}
				}
				close(done)
			}()
			runtime.Gosched()
			if !before {
				delete(c)
				runtime.Gosched()
			}
			select {
			case <-done:
				t.Errorf("deleted case ran (send=%v deleted before=%v)", send, before)
			default:
			}
		}
	}
}
