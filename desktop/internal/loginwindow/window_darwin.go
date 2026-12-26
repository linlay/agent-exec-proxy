//go:build darwin && cgo

// Package loginwindow isolates remote sign-in from the privileged panel.
package loginwindow

/*
#cgo CFLAGS: -x objective-c -fobjc-arc -fblocks
#cgo LDFLAGS: -framework Cocoa -framework WebKit
#include <stdint.h>
#include <stdlib.h>
void controllerLogin(uintptr_t handle, const char *config, int logout);
void controllerCancel(uintptr_t handle);
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"runtime/cgo"
	"unsafe"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

type result struct {
	body []byte
	err  error
}

//export controllerLoginDone
func controllerLoginDone(id C.uintptr_t, data *C.char, status C.int) {
	handle := cgo.Handle(id)
	ch := handle.Value().(chan result)
	handle.Delete()
	switch status {
	case 0:
		ch <- result{body: []byte(C.GoString(data))}
	case 1:
		ch <- result{err: context.Canceled}
	default:
		ch <- result{err: errors.New("登录服务未能验证会话，请重新登录")}
	}
}

func run(ctx context.Context, cfg config.AuthConfig, logout C.int) ([]byte, error) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	data := C.CString(string(raw))
	defer C.free(unsafe.Pointer(data))
	ch := make(chan result, 1)
	id := C.uintptr_t(cgo.NewHandle(ch))
	C.controllerLogin(id, data, logout)
	select {
	case <-ctx.Done():
		C.controllerCancel(id)
		return nil, ctx.Err()
	case r := <-ch:
		return r.body, r.err
	}
}

func Exchange(ctx context.Context, cfg config.AuthConfig) ([]byte, error) {
	return run(ctx, cfg, 0)
}

func Logout(ctx context.Context, cfg config.AuthConfig) error {
	_, err := run(ctx, cfg, 1)
	return err
}
