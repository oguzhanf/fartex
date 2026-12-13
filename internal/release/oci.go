package release

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const maxOCIJSON = 4 << 20

// OCIDigests reads an OCI image archive that holds one image and returns the
// digest of its manifest and the digest of its config. It checks that the
// manifest bytes hash to the digest in the index.
func OCIDigests(path string) (manifest, config string, err error) {
	file, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer file.Close()
	var index, manifestBytes []byte
	var wantManifest string
	reader := tar.NewReader(file)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", "", fmt.Errorf("the archive is damaged: %w", err)
		}
		name := strings.TrimPrefix(header.Name, "./")
		wanted := name == "index.json" || (wantManifest != "" && name == "blobs/sha256/"+strings.TrimPrefix(wantManifest, "sha256:"))
		if !wanted {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(reader, maxOCIJSON+1))
		if err != nil || len(data) > maxOCIJSON {
			return "", "", errors.New("an archive entry is too large or cannot be read")
		}
		if name == "index.json" {
			index = data
			var parsed struct {
				Manifests []struct {
					Digest string `json:"digest"`
				} `json:"manifests"`
			}
			if json.Unmarshal(data, &parsed) != nil || len(parsed.Manifests) != 1 || !digestPattern.MatchString(parsed.Manifests[0].Digest) {
				return "", "", errors.New("the archive must hold exactly one image")
			}
			wantManifest = parsed.Manifests[0].Digest
			continue
		}
		manifestBytes = data
	}
	if index == nil {
		return "", "", errors.New("the archive has no index.json, so it is not an OCI image archive")
	}
	if manifestBytes == nil {
		// The manifest may come before the index in the archive. Read again.
		return ociSecondPass(path, wantManifest)
	}
	return checkManifest(wantManifest, manifestBytes)
}

func ociSecondPass(path, want string) (string, string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer file.Close()
	reader := tar.NewReader(file)
	for {
		header, err := reader.Next()
		if err != nil {
			return "", "", errors.New("the archive does not hold the manifest that its index names")
		}
		if strings.TrimPrefix(header.Name, "./") == "blobs/sha256/"+strings.TrimPrefix(want, "sha256:") {
			data, err := io.ReadAll(io.LimitReader(reader, maxOCIJSON+1))
			if err != nil || len(data) > maxOCIJSON {
				return "", "", errors.New("the manifest cannot be read")
			}
			return checkManifest(want, data)
		}
	}
}

func checkManifest(want string, data []byte) (string, string, error) {
	if "sha256:"+sumHex(data) != want {
		return "", "", errors.New("the manifest does not match its digest")
	}
	var parsed struct {
		Config struct {
			Digest string `json:"digest"`
		} `json:"config"`
	}
	if json.Unmarshal(data, &parsed) != nil || !digestPattern.MatchString(parsed.Config.Digest) {
		return "", "", errors.New("the manifest has no valid config digest")
	}
	return want, parsed.Config.Digest, nil
}

// readEntry returns the bytes of one tar entry of an archive, up to a limit.
func readEntry(path, name string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader := tar.NewReader(file)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("the archive has no %s", name)
		}
		if err != nil {
			return nil, fmt.Errorf("the archive is damaged: %w", err)
		}
		if strings.TrimPrefix(header.Name, "./") != name {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(reader, maxOCIJSON+1))
		if err != nil || len(data) > maxOCIJSON {
			return nil, fmt.Errorf("%s is too large or cannot be read", name)
		}
		return data, nil
	}
}

func blobName(digest string) string { return "blobs/sha256/" + strings.TrimPrefix(digest, "sha256:") }

// OCIPlatformDigests reads an OCI archive that holds one image or one image
// index (the archive of a multi-platform image) and returns the manifest digest
// and the config digest of the image for the given platform.
func OCIPlatformDigests(path, osName, arch string) (manifest, config string, err error) {
	indexBytes, err := readEntry(path, "index.json")
	if err != nil {
		return "", "", err
	}
	var top struct {
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if json.Unmarshal(indexBytes, &top) != nil || len(top.Manifests) != 1 || !digestPattern.MatchString(top.Manifests[0].Digest) {
		return "", "", errors.New("the archive must hold exactly one image or one image index")
	}
	first := top.Manifests[0].Digest
	data, err := readEntry(path, blobName(first))
	if err != nil {
		return "", "", err
	}
	if "sha256:"+sumHex(data) != first {
		return "", "", errors.New("a blob does not match its digest")
	}
	var nested struct {
		Manifests []struct {
			Digest   string `json:"digest"`
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if json.Unmarshal(data, &nested) != nil || len(nested.Manifests) == 0 {
		// A single manifest.
		return checkManifest(first, data)
	}
	for _, entry := range nested.Manifests {
		if entry.Platform.OS != osName || entry.Platform.Architecture != arch || !digestPattern.MatchString(entry.Digest) {
			continue
		}
		body, err := readEntry(path, blobName(entry.Digest))
		if err != nil {
			continue
		}
		return checkManifest(entry.Digest, body)
	}
	return "", "", fmt.Errorf("the archive has no image for %s/%s", osName, arch)
}

// AddDockerManifest copies an OCI archive and adds a manifest.json, so that the
// same file loads in engines that read only the older format (Docker before 27,
// Podman) and in engines that read the OCI index. The tags are the names the
// engine gives the image on load. An archive that has a manifest.json is copied
// unchanged. The result is the same for the same input.
func AddDockerManifest(src, dst string, tags ...string) error {
	if _, err := readEntry(src, "manifest.json"); err == nil {
		return copyArchive(src, dst)
	}
	manifestDigest, configDigest, err := OCIDigests(src)
	if err != nil {
		return err
	}
	manifestBytes, err := readEntry(src, blobName(manifestDigest))
	if err != nil {
		return err
	}
	var parsed struct {
		Layers []struct {
			Digest string `json:"digest"`
		} `json:"layers"`
	}
	if json.Unmarshal(manifestBytes, &parsed) != nil {
		return errors.New("the manifest cannot be read")
	}
	layers := make([]string, 0, len(parsed.Layers))
	for _, layer := range parsed.Layers {
		if !digestPattern.MatchString(layer.Digest) {
			return errors.New("a layer has no valid digest")
		}
		layers = append(layers, blobName(layer.Digest))
	}
	entry := []map[string]any{{"Config": blobName(configDigest), "RepoTags": tags, "Layers": layers}}
	body, err := json.Marshal(entry)
	if err != nil {
		return err
	}

	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	writer := tar.NewWriter(out)
	reader := tar.NewReader(in)
	hasManifest := false
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			out.Close()
			return fmt.Errorf("the archive is damaged: %w", err)
		}
		if strings.TrimPrefix(header.Name, "./") == "manifest.json" {
			hasManifest = true
		}
		if err := writer.WriteHeader(header); err != nil {
			out.Close()
			return err
		}
		if _, err := io.Copy(writer, reader); err != nil {
			out.Close()
			return err
		}
	}
	if !hasManifest {
		header := &tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}
		if err := writer.WriteHeader(header); err != nil {
			out.Close()
			return err
		}
		if _, err := writer.Write(body); err != nil {
			out.Close()
			return err
		}
	}
	if err := writer.Close(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func copyArchive(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// ArchiveImageDigests reads the digests of the image for a platform from an image
// archive in either format: an OCI layout (manifest digest and config digest) or
// the older Docker format (config digest only, the manifest digest is empty).
func ArchiveImageDigests(path, osName, arch string) (manifest, config string, err error) {
	if manifest, config, err = OCIPlatformDigests(path, osName, arch); err == nil {
		return manifest, config, nil
	}
	data, readErr := readEntry(path, "manifest.json")
	if readErr != nil {
		return "", "", err
	}
	var list []struct {
		Config string `json:"Config"`
	}
	if json.Unmarshal(data, &list) != nil || len(list) != 1 || list[0].Config == "" {
		return "", "", errors.New("the archive must hold exactly one image")
	}
	body, readErr := readEntry(path, strings.TrimPrefix(list[0].Config, "./"))
	if readErr != nil {
		return "", "", readErr
	}
	return "", "sha256:" + sumHex(body), nil
}

// ArchiveTags reads the names an engine can apply while loading an archive.
// OCI's short reference annotation is a tag within the named repository.
func ArchiveTags(path string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader := tar.NewReader(file)
	var tags []string
	found := map[string]bool{}
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("the image archive is damaged")
		}
		name := strings.TrimPrefix(header.Name, "./")
		if name != "manifest.json" && name != "index.json" {
			continue
		}
		if found[name] || header.Typeflag != tar.TypeReg || header.Size > maxOCIJSON {
			return nil, errors.New("the image archive has invalid or repeated image metadata")
		}
		found[name] = true
		data, err := io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
		if name == "manifest.json" {
			var images []struct {
				Tags []string `json:"RepoTags"`
			}
			if json.Unmarshal(data, &images) != nil || len(images) == 0 {
				return nil, errors.New("the image archive has an invalid Docker manifest")
			}
			for _, image := range images {
				tags = append(tags, image.Tags...)
			}
			continue
		}
		var index struct {
			Manifests []struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"manifests"`
		}
		if json.Unmarshal(data, &index) != nil || len(index.Manifests) == 0 {
			return nil, errors.New("the image archive has an invalid OCI index")
		}
		for _, descriptor := range index.Manifests {
			if tag := descriptor.Annotations["io.containerd.image.name"]; tag != "" {
				tags = append(tags, tag)
			}
			if tag := descriptor.Annotations["org.opencontainers.image.ref.name"]; strings.ContainsAny(tag, "/:@") {
				tags = append(tags, tag)
			}
		}
	}
	if len(found) == 0 {
		return nil, errors.New("the image archive has no Docker manifest or OCI index")
	}
	return tags, nil
}
