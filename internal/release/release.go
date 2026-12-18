// Package release holds what the launcher knows about its own release: the
// image digests that are compiled into it, the strict reader of SHA256SUMS,
// the offline bundle format, and minisign signature verification.
package release

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// Services are the base images that Fartex builds itself. Each is published as
// <registry>/fartex-<service>.
var Services = []string{"api", "collector", "detect", "gateway", "agents", "connectors"}

// AnalysisServices are available as a complete optional release set on amd64.
var AnalysisServices = []string{"analysis", "lake-query", "yara"}

var (
	digestPattern   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	hexPattern      = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	registryPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*(:[0-9]{1,5})?(/[a-z0-9][a-z0-9._-]*)*$`)
	archPattern     = regexp.MustCompile(`^[a-z0-9]{3,10}$`)
)

// ValidRegistryPath checks a registry and its optional namespace.
func ValidRegistryPath(path string) bool { return registryPattern.MatchString(path) }

// Image is one Fartex image of a release. Manifest is the digest that a
// registry knows it by. Config is the digest of the image configuration, which
// some engines (the classic Docker store, Podman) report as the image ID.
type Image struct {
	Service  string
	Manifest string
	Config   string
}

// Info is what a launcher build carries about its release.
type Info struct {
	Version  string
	Registry string
	Images   []Image
	// Bundles maps an architecture to the SHA-256 of that architecture's
	// offline bundle.
	Bundles map[string]string
}

// ParseInfo reads the strings that the linker puts into the launcher. All of
// the image string may be empty (a development build). A partial set is an
// error.
func ParseInfo(version, registry, images, bundles string) (Info, error) {
	info := Info{Version: version, Registry: registry, Bundles: map[string]string{}}
	if registry != "" && !ValidRegistryPath(registry) {
		return info, errors.New("the compiled-in registry is not valid")
	}
	if images != "" {
		seen := make(map[string]bool, len(Services)+len(AnalysisServices))
		for _, entry := range strings.Split(images, ",") {
			service, ids, ok := strings.Cut(entry, "=")
			manifest, config, ok2 := strings.Cut(ids, "/")
			if !ok || !ok2 || seen[service] || !validService(service) || !digestPattern.MatchString(manifest) || !digestPattern.MatchString(config) {
				return info, fmt.Errorf("the compiled-in image list is not valid: %q", entry)
			}
			seen[service] = true
			info.Images = append(info.Images, Image{Service: service, Manifest: manifest, Config: config})
		}
		if !info.HasDigests() || (len(seen) != len(Services) && len(seen) != len(Services)+len(AnalysisServices)) {
			return info, errors.New("the compiled-in image list is incomplete")
		}
	}
	if bundles != "" {
		for _, entry := range strings.Split(bundles, ",") {
			arch, sum, ok := strings.Cut(entry, "=")
			if !ok || !archPattern.MatchString(arch) || !hexPattern.MatchString(sum) {
				return info, fmt.Errorf("the compiled-in bundle list is not valid: %q", entry)
			}
			info.Bundles[arch] = strings.ToLower(sum)
		}
	}
	return info, nil
}

func validService(name string) bool {
	for _, service := range Services {
		if service == name {
			return true
		}
	}
	for _, service := range AnalysisServices {
		if service == name {
			return true
		}
	}
	return false
}

// HasDigests says whether this is a release build, with image digests.
func (i Info) HasDigests() bool {
	for _, service := range Services {
		if _, ok := i.Image(service); !ok {
			return false
		}
	}
	return true
}

// Image returns the image of a service.
func (i Info) Image(service string) (Image, bool) {
	for _, image := range i.Images {
		if image.Service == service {
			return image, true
		}
	}
	return Image{}, false
}

// Ref is the registry reference of a service image, by digest.
func (i Info) Ref(service string) string {
	image, ok := i.Image(service)
	if !ok || i.Registry == "" {
		return ""
	}
	return i.Registry + "/fartex-" + service + "@" + image.Manifest
}

// ParseSums reads SHA256SUMS strictly. A line is a 64-digit hexadecimal
// checksum, one or two spaces or a space and an asterisk, and a bare file name.
func ParseSums(text string) (map[string]string, error) {
	return parseSums(text, false)
}

// ParseReleaseSums also accepts the relative paths that build.sh emits for
// images, licences and SBOMs. Preserve every path so only a root-level entry
// can match the launcher's lookup by bare filename.
func ParseReleaseSums(text string) (map[string]string, error) {
	return parseSums(text, true)
}

func parseSums(text string, allowNested bool) (map[string]string, error) {
	sums := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if line == "" {
			continue
		}
		if len(line) < 67 || !hexPattern.MatchString(line[:64]) {
			return nil, fmt.Errorf("a line of the checksum file is not valid")
		}
		rest := line[64:]
		switch {
		case strings.HasPrefix(rest, "  "):
			rest = rest[2:]
		case strings.HasPrefix(rest, " *"), strings.HasPrefix(rest, " "):
			rest = rest[1+strings.Count(rest[:2], "*"):]
		default:
			return nil, errors.New("a line of the checksum file is not valid")
		}
		if strings.ContainsAny(rest, ":\\ \t\r\x00") || !allowNested && strings.Contains(rest, "/") {
			return nil, errors.New("invalid checksum file name")
		}
		for _, part := range strings.Split(rest, "/") {
			if part == "" || part == "." || part == ".." {
				return nil, errors.New("invalid checksum path component")
			}
		}
		if _, dup := sums[rest]; dup {
			return nil, errors.New("the checksum file names a file twice")
		}
		sums[rest] = strings.ToLower(line[:64])
	}
	if len(sums) == 0 {
		return nil, errors.New("the checksum file is empty")
	}
	return sums, nil
}

func sumHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// FileSHA256 returns the lowercase hexadecimal SHA-256 of a file.
func FileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// FileSHA256Bytes returns the SHA-256 of data as lowercase hexadecimal.
func FileSHA256Bytes(data []byte) (string, error) { return sumHex(data), nil }
