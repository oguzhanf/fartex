package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/oguzhanf/fartex/internal/release"
)

const bundleUsage = "Usage: fartex bundle create --out FILE [--registry PATH] | fartex bundle pack --from-dir DIR --version V --arch ARCH --out FILE | fartex bundle verify FILE [--sha256 HEX] | fartex bundle oci-digests ARCHIVE"

var memberName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,80}$`)

func (l *Launcher) cmdBundle(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(l.out, bundleUsage)
		return 2
	}
	switch args[0] {
	case "create":
		return l.bundleCreate(ctx, args[1:])
	case "pack":
		return l.bundlePack(args[1:])
	case "verify":
		return l.bundleVerify(args[1:])
	case "oci-digests":
		return l.bundleOCIDigests(args[1:])
	}
	fmt.Fprintln(l.out, bundleUsage)
	return 2
}

func (l *Launcher) bundleVerify(args []string) int {
	var file, sum string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--sha256" && i+1 < len(args):
			sum = args[i+1]
			i++
		case strings.HasPrefix(args[i], "-") || file != "":
			fmt.Fprintln(l.out, bundleUsage)
			return 2
		default:
			file = args[i]
		}
	}
	if file == "" {
		fmt.Fprintln(l.out, bundleUsage)
		return 2
	}
	if sum != "" && !validSHA256(sum) {
		fmt.Fprintln(l.out, "The SHA-256 must be 64 hexadecimal digits.")
		return 2
	}
	sum, err := l.bundleChecksum(file, l.hostArch(), sum)
	if err != nil {
		fmt.Fprintln(l.out, err.Error())
		return 1
	}
	manifest, err := release.ReadBundle(file, sum, "")
	if err != nil {
		fmt.Fprintf(l.out, "The bundle was refused: %s.\n", err)
		return 1
	}
	if manifest.Version != l.info.Version {
		fmt.Fprintln(l.out, "The bundle version differs from the signed release.")
		return 1
	}
	fmt.Fprintf(l.out, "The bundle is valid. Fartex %s for %s, %d images:\n", manifest.Version, manifest.Arch, len(manifest.Images))
	for _, m := range manifest.Images {
		fmt.Fprintf(l.out, "  %s (%d bytes)\n", m.Ref, m.Size)
	}
	return 0
}

type bundleSource struct {
	member release.Member
	path   string
}

func (l *Launcher) writeBundle(out, version, arch string, sources []bundleSource) error {
	manifest := release.Manifest{Schema: 1, Version: version, Arch: arch}
	paths := map[string]string{}
	for _, s := range sources {
		member := s.member
		member.File = "images/" + member.Name + ".tar"
		sum, err := release.FileSHA256(s.path)
		if err != nil {
			return err
		}
		info, err := os.Stat(s.path)
		if err != nil {
			return err
		}
		member.SHA256, member.Size = sum, info.Size()
		manifest.Images = append(manifest.Images, member)
		paths[member.Name] = s.path
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	partial := out + ".partial"
	file, err := os.OpenFile(partial, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	err = release.WriteBundle(file, manifest, func(m release.Member) (io.ReadCloser, error) { return os.Open(paths[m.Name]) })
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(partial)
		return err
	}
	return os.Rename(partial, out)
}

func (l *Launcher) printBundleResult(out string) int {
	sum, err := release.FileSHA256(out)
	if err != nil {
		fmt.Fprintln(l.out, "The bundle cannot be read back.")
		return 1
	}
	fmt.Fprintf(l.out, "Bundle written to %s\nSHA-256 %s\nInstallation requires the publisher’s signed SHA256SUMS and SHA256SUMS.minisig beside the bundle.\n", out, sum)
	return 0
}

// bundlePack builds a bundle from image archives that already exist in a folder,
// with a members.json that names them. The release script uses it. It needs no
// container engine, and the same input gives the same bundle.
func (l *Launcher) bundlePack(args []string) int {
	var dir, version, arch, out string
	flags := flag.NewFlagSet("pack", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&dir, "from-dir", "", "")
	flags.StringVar(&version, "version", "", "")
	flags.StringVar(&arch, "arch", "", "")
	flags.StringVar(&out, "out", "", "")
	if flags.Parse(args) != nil || dir == "" || version == "" || arch == "" || out == "" || flags.NArg() != 0 {
		fmt.Fprintln(l.out, bundleUsage)
		return 2
	}
	data, err := os.ReadFile(filepath.Join(dir, "members.json"))
	if err != nil {
		fmt.Fprintln(l.out, "The folder has no members.json.")
		return 1
	}
	var members []release.Member
	if json.Unmarshal(data, &members) != nil || len(members) == 0 {
		fmt.Fprintln(l.out, "members.json is not valid.")
		return 1
	}
	work, err := os.MkdirTemp(filepath.Dir(absPath(out)), ".fartex-pack-")
	if err != nil {
		fmt.Fprintln(l.out, "A temporary folder cannot be created next to the bundle.")
		return 1
	}
	defer os.RemoveAll(work)
	var sources []bundleSource
	for _, m := range members {
		if !memberName.MatchString(m.Name) || m.Ref == "" {
			fmt.Fprintf(l.out, "members.json names %q, which is not allowed.\n", m.Name)
			return 1
		}
		src := filepath.Join(dir, m.Name+".tar")
		manifest, config, err := release.ArchiveImageDigests(src, "linux", arch)
		if err != nil {
			fmt.Fprintf(l.out, "The image archive %s was refused: %v.\n", m.Name, err)
			return 1
		}
		if (m.Manifest != "" && manifest != "" && m.Manifest != manifest) || (m.Config != "" && m.Config != config) {
			fmt.Fprintf(l.out, "The image archive %s does not hold the image that members.json names.\n", m.Name)
			return 1
		}
		if m.Manifest == "" {
			m.Manifest = manifest
		}
		m.Config = config
		// The archive also gets a manifest.json, so that engines that do not read an
		// OCI layout can load it.
		tag, _, _ := strings.Cut(m.Ref, "@")
		packed := filepath.Join(work, m.Name+".tar")
		if err := release.AddDockerManifest(src, packed, tag); err != nil {
			fmt.Fprintf(l.out, "The image archive %s could not be prepared: %v.\n", m.Name, err)
			return 1
		}
		sources = append(sources, bundleSource{member: m, path: packed})
	}
	if err := l.writeBundle(out, version, arch, sources); err != nil {
		fmt.Fprintf(l.out, "The bundle could not be written: %v\n", err)
		return 1
	}
	return l.printBundleResult(out)
}

// bundleCreate saves the images of this release from the local engine, pulling
// them first when they are missing and the registry is reachable.
func (l *Launcher) bundleCreate(ctx context.Context, args []string) int {
	var out, registry, runtimeName string
	flags := flag.NewFlagSet("create", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&out, "out", "", "")
	flags.StringVar(&registry, "registry", "", "")
	flags.StringVar(&runtimeName, "runtime", "", "")
	if flags.Parse(args) != nil || out == "" || flags.NArg() != 0 {
		fmt.Fprintln(l.out, bundleUsage)
		return 2
	}
	if !l.info.HasDigests() {
		fmt.Fprintln(l.out, "This is a development build and has no release digests. A bundle can be made only by a release build.")
		return 1
	}
	if !l.selectRuntime(ctx, runtimeName) || !l.runtimeRunning(ctx) {
		fmt.Fprintln(l.out, "A running container engine is needed to make a bundle. Start Docker or Podman and try again.")
		return 1
	}
	arch := l.engineArch(ctx)
	if arch == "" {
		arch = l.hostArch()
	}
	work, err := os.MkdirTemp(filepath.Dir(absPath(out)), ".fartex-bundle-")
	if err != nil {
		fmt.Fprintln(l.out, "A temporary folder cannot be created next to the bundle.")
		return 1
	}
	defer os.RemoveAll(work)
	run := &installRun{l: l, opts: installOptions{registry: registry}, version: l.info.Version}
	var sources []bundleSource
	_, hasAnalysis := l.info.Image("analysis")
	for _, item := range l.imageItems(l.info.Version, registry, arch == "amd64" && hasAnalysis) {
		item := item
		if id, present := l.imageID(ctx, item.local); !present || !item.accepts(id) {
			if err := run.pull(ctx, &item); err != nil {
				fmt.Fprintf(l.out, "The image %s is not on this machine and could not be downloaded: %s.\n", item.name, redact(err.Error()))
				return 1
			}
			if item.pullRef != item.local {
				if r := l.tagImage(ctx, item.pullRef, item.local); !r.ok() {
					fmt.Fprintf(l.out, "The image %s could not be named.\n", item.name)
					return 1
				}
			}
			if err := run.verify(ctx, &item); err != nil {
				fmt.Fprintln(l.out, capitalFirst(err.Error())+".")
				return 1
			}
		}
		path := filepath.Join(work, item.name+".tar")
		if r := l.containerCommand(ctx, "save", "-o", path, item.local); !r.ok() {
			fmt.Fprintf(l.out, "The image %s could not be saved: %s\n", item.name, firstLine(redact(r.stderr)))
			return 1
		}
		member := release.Member{Name: item.name, Ref: item.local}
		if len(item.want) == 2 {
			member.Manifest, member.Config = item.want[0], item.want[1]
		} else {
			manifest, config, err := release.ArchiveImageDigests(path, "linux", arch)
			if err != nil {
				fmt.Fprintf(l.out, "The saved image %s could not be read: %v.\n", item.name, err)
				return 1
			}
			member.Manifest, member.Config = manifest, config
		}
		sources = append(sources, bundleSource{member: member, path: path})
	}
	if err := l.writeBundle(out, l.info.Version, arch, sources); err != nil {
		fmt.Fprintf(l.out, "The bundle could not be written: %v\n", err)
		return 1
	}
	return l.printBundleResult(out)
}

func absPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

var errNoUpdateHost = errors.New("no release host")

// bundleOCIDigests prints the manifest digest and the config digest of an OCI
// image archive, as "sha256:M/sha256:C". The release script uses it.
func (l *Launcher) bundleOCIDigests(args []string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(l.out, bundleUsage)
		return 2
	}
	manifest, config, err := release.OCIDigests(args[0])
	if err != nil {
		fmt.Fprintf(l.out, "The archive was refused: %v.\n", err)
		return 1
	}
	fmt.Fprintf(l.out, "%s/%s\n", manifest, config)
	return 0
}
