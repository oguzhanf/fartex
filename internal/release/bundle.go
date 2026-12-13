package release

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// BundleManifestName is the first file of every bundle.
const BundleManifestName = "bundle.json"

// maxBundleManifest limits the size of bundle.json that is read into memory.
const maxBundleManifest = 1 << 20

var memberFile = regexp.MustCompile(`^images/[a-z0-9][a-z0-9._-]{0,80}\.tar$`)

func validMemberFile(name string) bool { return memberFile.MatchString(name) }

// Member is one image archive inside a bundle. Ref is the name the image gets
// on the machine. Manifest and Config are the digests the image must have
// after it is loaded (empty for a third-party image that is pinned in the kit).
type Member struct {
	Name     string `json:"name"`
	Ref      string `json:"ref"`
	File     string `json:"file"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	Manifest string `json:"manifest,omitempty"`
	Config   string `json:"config,omitempty"`
}

// Manifest is bundle.json.
type Manifest struct {
	Schema  int      `json:"schema"`
	Version string   `json:"version"`
	Arch    string   `json:"arch"`
	Images  []Member `json:"images"`
}

// WriteBundle writes a bundle as a tar stream. The output depends only on the
// input: members are sorted, and owner, mode and time are fixed.
func WriteBundle(w io.Writer, manifest Manifest, open func(Member) (io.ReadCloser, error)) error {
	sort.Slice(manifest.Images, func(i, j int) bool { return manifest.Images[i].File < manifest.Images[j].File })
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tw := tar.NewWriter(w)
	header := func(name string, size int64) *tar.Header {
		return &tar.Header{Name: name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg, Format: tar.FormatPAX}
	}
	if err := tw.WriteHeader(header(BundleManifestName, int64(len(data)))); err != nil {
		return err
	}
	if _, err := tw.Write(data); err != nil {
		return err
	}
	for _, member := range manifest.Images {
		if !validMemberFile(member.File) {
			return fmt.Errorf("bundle member name %q is not allowed", member.File)
		}
		source, err := open(member)
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(header(member.File, member.Size)); err != nil {
			source.Close()
			return err
		}
		hash := sha256.New()
		n, err := io.Copy(io.MultiWriter(tw, hash), source)
		source.Close()
		if err != nil {
			return err
		}
		if n != member.Size || hex.EncodeToString(hash.Sum(nil)) != member.SHA256 {
			return fmt.Errorf("bundle member %s does not match its recorded size and checksum", member.File)
		}
	}
	return tw.Close()
}

// ReadBundle reads a bundle in one pass. It hashes the whole file and compares
// it with wantSHA256, checks every member against bundle.json, and, when dir is
// not empty, writes the members there. When anything is wrong it removes what
// it wrote and returns an error, so nothing from an unverified bundle is left
// to be loaded. dir must not exist yet.
func ReadBundle(path, wantSHA256, dir string) (Manifest, error) {
	var manifest Manifest
	wantSHA256 = strings.ToLower(strings.TrimSpace(wantSHA256))
	if !hexPattern.MatchString(wantSHA256) {
		return manifest, errors.New("there is no checksum to check the bundle against; give the SHA-256 from the release's SHA256SUMS file with --sha256")
	}
	file, err := os.Open(path)
	if err != nil {
		return manifest, fmt.Errorf("the bundle cannot be opened: %w", err)
	}
	defer file.Close()
	hash := sha256.New()
	reader := tar.NewReader(io.TeeReader(file, hash))
	created := false
	fail := func(err error) (Manifest, error) {
		if created {
			os.RemoveAll(dir)
		}
		return Manifest{}, err
	}
	if dir != "" {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return manifest, err
		}
		created = true
	}
	first := true
	seen := map[string]bool{}
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fail(fmt.Errorf("the bundle is damaged: %w", err))
		}
		if header.Typeflag != tar.TypeReg {
			return fail(errors.New("the bundle holds something that is not a plain file"))
		}
		if first {
			first = false
			if header.Name != BundleManifestName || header.Size > maxBundleManifest {
				return fail(errors.New("the bundle does not start with its manifest"))
			}
			data, err := io.ReadAll(io.LimitReader(reader, maxBundleManifest))
			if err != nil || json.Unmarshal(data, &manifest) != nil || manifest.Schema != 1 {
				return fail(errors.New("the bundle manifest cannot be read"))
			}
			for _, member := range manifest.Images {
				if !validMemberFile(member.File) || !hexPattern.MatchString(member.SHA256) || member.Size < 0 {
					return fail(errors.New("the bundle manifest names a member that is not allowed"))
				}
			}
			continue
		}
		var member *Member
		for i := range manifest.Images {
			if manifest.Images[i].File == header.Name {
				member = &manifest.Images[i]
			}
		}
		if member == nil || seen[header.Name] || header.Size != member.Size {
			return fail(fmt.Errorf("the bundle holds %q, which its manifest does not list correctly", header.Name))
		}
		seen[header.Name] = true
		var out io.Writer = io.Discard
		var target *os.File
		if dir != "" {
			target, err = os.OpenFile(filepath.Join(dir, filepath.Base(header.Name)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return fail(err)
			}
			out = target
		}
		memberHash := sha256.New()
		_, err = io.Copy(io.MultiWriter(out, memberHash), reader)
		if target != nil {
			if cerr := target.Close(); err == nil {
				err = cerr
			}
		}
		if err != nil {
			return fail(err)
		}
		if hex.EncodeToString(memberHash.Sum(nil)) != member.SHA256 {
			return fail(fmt.Errorf("the bundle member %s is damaged (its checksum does not match)", header.Name))
		}
	}
	if first {
		return fail(errors.New("the bundle is empty"))
	}
	if _, err := io.Copy(io.Discard, io.TeeReader(file, hash)); err != nil {
		return fail(err)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != wantSHA256 {
		return fail(errors.New("the bundle checksum does not match, so it was refused (it is damaged or it is not the release you expected)"))
	}
	for _, member := range manifest.Images {
		if !seen[member.File] {
			return fail(fmt.Errorf("the bundle is missing %s", member.File))
		}
	}
	return manifest, nil
}

// MemberPath is where ReadBundle wrote a member inside dir.
func MemberPath(dir string, member Member) string {
	return filepath.Join(dir, filepath.Base(member.File))
}
