package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

type bundleFile struct {
	name string
	path string
	mode int64
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func wrapBase64(b64 string, width int) string {
	var out strings.Builder
	out.Grow(len(b64) + len(b64)/width + 2)
	for i := 0; i < len(b64); i += width {
		end := i + width
		if end > len(b64) {
			end = len(b64)
		}
		out.WriteString(b64[i:end])
		out.WriteByte('\n')
	}
	return out.String()
}

func main() {
	tmplPath := flag.String("template", "android/launcher.sh.tmpl", "Launcher shell template")
	appPath := flag.String("app", "dist/quickagent-imgui-arm64", "Compiled ARM64 Dear ImGui binary")
	linkPath := flag.String("link", "dist/quickagent-link-arm64", "Compiled ARM64 quickagent-link binary")
	outPath := flag.String("out", "QuickAgent.sh", "Output self-extracting QuickAgent.sh")
	flag.Parse()

	tmplRaw, err := os.ReadFile(*tmplPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read template: %v\n", err)
		os.Exit(1)
	}
	tmpl := strings.ReplaceAll(string(tmplRaw), "\r\n", "\n")

	// Zero APK — only pure ARM64 ELF native binaries
	files := []bundleFile{
		{name: "quickagent", path: *appPath, mode: 0o755},
		{name: "quickagent-link", path: *linkPath, mode: 0o755},
	}

	hashes := map[string]string{}
	var tarBuf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&tarBuf, gzip.BestCompression)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gzip init: %v\n", err)
		os.Exit(1)
	}
	tw := tar.NewWriter(gz)

	for _, bf := range files {
		data, err := os.ReadFile(bf.path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read %s: %v\n", bf.path, err)
			os.Exit(1)
		}
		hashes[bf.name] = sha256Hex(data)
		hdr := &tar.Header{
			Name:     bf.name,
			Mode:     bf.mode,
			Size:     int64(len(data)),
			ModTime:  time.Unix(0, 0).UTC(),
			Typeflag: tar.TypeReg,
			Uid:      0,
			Gid:      0,
			Uname:    "root",
			Gname:    "root",
		}
		if err := tw.WriteHeader(hdr); err != nil {
			fmt.Fprintf(os.Stderr, "tar header %s: %v\n", bf.name, err)
			os.Exit(1)
		}
		if _, err := tw.Write(data); err != nil {
			fmt.Fprintf(os.Stderr, "tar write %s: %v\n", bf.name, err)
			os.Exit(1)
		}
	}
	if err := tw.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "tar close: %v\n", err)
		os.Exit(1)
	}
	if err := gz.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "gzip close: %v\n", err)
		os.Exit(1)
	}

	script := tmpl
	script = strings.ReplaceAll(script, "__SHA256_QUICKAGENT__", hashes["quickagent"])
	script = strings.ReplaceAll(script, "__SHA256_LINK__", hashes["quickagent-link"])
	if !strings.HasSuffix(script, "__PAYLOAD__\n") {
		script = strings.TrimRight(script, "\n") + "\n__PAYLOAD__\n"
	}

	b64 := wrapBase64(base64.StdEncoding.EncodeToString(tarBuf.Bytes()), 76)
	finalBytes := append([]byte(script), []byte(b64)...)

	if err := os.WriteFile(*outPath, finalBytes, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "write %s: %v\n", *outPath, err)
		os.Exit(1)
	}

	fmt.Printf("Packed %s (%d bytes, ZERO APK)\n", *outPath, len(finalBytes))
	fmt.Printf("  quickagent      sha256: %s\n", hashes["quickagent"])
	fmt.Printf("  quickagent-link sha256: %s\n", hashes["quickagent-link"])
}
