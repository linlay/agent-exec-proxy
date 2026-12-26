package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/linlay/agent-exec-proxy/desktop/internal/artwork"
)

func main() {
	for _, s := range []int{16, 32, 128, 256, 512} {
		for _, scale := range []int{1, 2} {
			suffix := ""
			if scale == 2 {
				suffix = "@2x"
			}
			name := fmt.Sprintf("icon_%dx%d%s.png", s, s, suffix)
			if err := os.WriteFile(filepath.Join(os.Args[1], name), artwork.Icon(s*scale, false), 0644); err != nil {
				panic(err)
			}
		}
	}
}
