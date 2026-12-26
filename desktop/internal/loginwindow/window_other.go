//go:build !darwin || !cgo

package loginwindow

import (
	"context"
	"errors"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

func Exchange(context.Context, config.AuthConfig) ([]byte, error) {
	return nil, errors.New("当前平台暂不支持内嵌网页登录，请使用 macOS 桌面版")
}

func Logout(context.Context, config.AuthConfig) error { return nil }
