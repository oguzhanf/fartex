// Package release holds what the launcher knows about its own release: the
// image digests that are compiled into it, the strict reader of SHA256SUMS,
// the offline bundle format, and the hook for a minisign signature check.
package release

import (
	"context"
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

// PlaceholderKey is the public key that the bootstraps and the launcher carry
// until the owner publishes a real minisign key. It never verifies anything.
const PlaceholderKey = "RWQ_REPLACE_WITH_PROJECT_PUBLIC_KEY"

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
		if rest == "" || strings.ContainsAny(rest, "/\\ \t") || rest == "." || rest == ".." {
			return nil, errors.New("a name in the checksum file is not a plain file name")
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

// ExecFunc runs a program. The launcher passes its own runner.
type ExecFunc func(ctx context.Context, name string, args ...string) (stdout, stderr string, exitCode int, err error)

// VerifySignature checks sumsPath against its minisign signature with the
// minisign program. It never reads or writes a key file: the public key is an
// argument. The placeholder key is refused, so an unsigned release is never
// reported as signed.
func VerifySignature(ctx context.Context, sumsPath, sigPath, publicKey string, run ExecFunc) (bool, error) {
	if strings.HasPrefix(publicKey, "RWQ_REPLACE_WITH_") {
		return false, errors.New("this release has no signing key yet (the key in this program is a placeholder), so the signature cannot be checked")
	}
	if run == nil {
		return false, errors.New("no way to run minisign")
	}
	_, stderr, code, err := run(ctx, "minisign", "-V", "-m", sumsPath, "-x", sigPath, "-P", publicKey)
	if err != nil || code != 0 {
		if code == -1 {
			return false, errors.New("minisign is not installed, so the signature cannot be checked")
		}
		return false, fmt.Errorf("the signature does not match: %s", strings.TrimSpace(stderr))
	}
	return true, nil
}

// FileSHA256Bytes returns the SHA-256 of data as lowercase hexadecimal.
func FileSHA256Bytes(data []byte) (string, error) { return sumHex(data), nil }
