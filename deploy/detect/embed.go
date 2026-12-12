// Package detect holds the files that describe what ships in the detection
// service image: the pinned versions and the source offer. The service reads the
// ruleset version from here.
package detect

import (
	"embed"
	"encoding/json"
	"errors"
)

// Files holds ruleset.json and SOURCE-OFFER.txt.
//
//go:embed ruleset.json SOURCE-OFFER.txt
var Files embed.FS

// Manifest is ruleset.json.
type Manifest struct {
	Engine struct {
		Name          string `json:"name"`
		Version       string `json:"version"`
		BinaryArchive struct {
			URL    string `json:"url"`
			SHA256 string `json:"sha256"`
		} `json:"binary_archive"`
		Source struct {
			Tag           string `json:"tag"`
			Commit        string `json:"commit"`
			ArchiveURL    string `json:"archive_url"`
			ArchiveSHA256 string `json:"archive_sha256"`
		} `json:"source"`
	} `json:"engine"`
	Ruleset struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Tag     string `json:"tag"`
		Commit  string `json:"commit"`
		Archive struct {
			URL    string `json:"url"`
			SHA256 string `json:"sha256"`
		} `json:"archive"`
		SigmaLicence struct {
			URL    string `json:"url"`
			SHA256 string `json:"sha256"`
		} `json:"sigma_licence"`
		DRLText struct {
			URL    string `json:"url"`
			SHA256 string `json:"sha256"`
		} `json:"drl_text"`
	} `json:"ruleset"`
}

// Load reads and checks the embedded manifest.
func Load() (Manifest, error) {
	data, err := Files.ReadFile("ruleset.json")
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, err
	}
	if m.Engine.Version == "" || m.Ruleset.Version == "" || len(m.Ruleset.Commit) < 7 {
		return Manifest{}, errors.New("ruleset.json is incomplete")
	}
	return m, nil
}
