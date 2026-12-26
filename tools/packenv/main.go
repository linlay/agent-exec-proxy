// Command packenv validates the public deployment once for the linker and installer.
package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

func main() {
	stage := flag.String("stage", "", "write installer metadata and example profile here")
	brand := flag.String("brand", "", "expected brand of the controller environment")
	desktop := flag.String("desktop", "", "Desktop env.<deployment> directory")
	brands := flag.String("brands", "../zenmind-desktop/brands", "Desktop brands directory")
	gateway := flag.String("gateway", "", "controller device gateway for -desktop")
	output := flag.String("out", "", "write a standalone public environment JSON")
	flag.Parse()
	if flag.NArg() > 1 || (*desktop != "" && flag.NArg() != 0) || ((*desktop == "") != (*gateway == "")) {
		log.Fatal("select either -desktop env.<deployment> -gateway https://… or one environment JSON/ZIP")
	}
	var env config.Environment
	var err error
	if *desktop != "" {
		env, err = desktopEnvironment(*desktop, *brands, *gateway)
	} else {
		env, err = config.LoadEnvironment(flag.Arg(0))
	}
	if err != nil {
		if *stage != "" && strings.EqualFold(filepath.Ext(flag.Arg(0)), ".zip") {
			log.Fatalf("无法读取执行控制器环境包，请使用 ./package.sh exec-proxy <环境名> 生成的 ZIP（%v）", err)
		}
		log.Fatal(err)
	}
	if *brand != "" && !strings.EqualFold(*brand, env.Brand) {
		log.Fatalf("BRAND=%s 与环境 %q 的品牌 %q 不一致，请检查 ENV_ZIP 或 ENV_NAME", *brand, env.ID, env.Brand)
	}
	data, err := json.Marshal(env)
	if err != nil || len(data) > 64<<10 {
		log.Fatal("cannot bundle environment")
	}
	if *stage != "" {
		if err := writeMetadata(*stage, env); err != nil {
			log.Fatal(err)
		}
	}
	if *output != "" {
		pretty, err := json.MarshalIndent(env, "", "  ")
		if err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(*output, append(pretty, '\n'), 0644); err != nil {
			log.Fatal(err)
		}
		return
	}
	fmt.Print(base64.RawStdEncoding.EncodeToString(data))
}

// The display brand becomes a path component, XML text and a volume name only
// at packaging time. Imported runtime display names remain unrestricted.
var packageBrand = regexp.MustCompile(`^[\pL\pN][\pL\pN ._-]*$`)

func writeMetadata(stage string, env config.Environment) error {
	if env.Brand != "" && !packageBrand.MatchString(env.Brand) {
		return errors.New("package brand must start with a letter or digit and use letters, numbers, spaces, dots, dashes or underscores")
	}
	var example map[string]any
	if err := readJSON("configs/proxy.example.json", &example); err != nil {
		return err
	}
	example["brand"], example["auth"], example["gatewayUrl"] = env.Brand, env.Auth, env.GatewayURL
	data, err := json.MarshalIndent(example, "", "  ")
	if err != nil {
		return err
	}
	for file, value := range map[string]string{
		"product-name": env.ProductName(), "bundle-id": env.BundleID(), "environment-id": env.ID,
		"proxy.example.json": string(data) + "\n",
	} {
		if err := os.WriteFile(filepath.Join(stage, file), []byte(value), 0644); err != nil {
			return err
		}
	}
	return nil
}
