package version

// Version is set by the linker for builds of the API.
var Version = "dev"

// The linker sets these for a release build. All are empty in a development
// build. They are strings because the linker can set only strings. The
// launcher reads them with the release package.
var (
	// Registry is the container registry path that holds the Fartex images,
	// for example ghcr.io/oguzhanf.
	Registry = ""
	// ImageDigests lists, for each Fartex image, its manifest digest and its
	// config digest: api=sha256:M/sha256:C,collector=...
	ImageDigests = ""
	// BundleSums lists the SHA-256 of the offline bundle of each architecture:
	// amd64=HEX,arm64=HEX
	BundleSums = ""
)
