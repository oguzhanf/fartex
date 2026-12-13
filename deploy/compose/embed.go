package compose

import _ "embed"

//go:embed kit.yaml
var Kit string

// Endpoint is the overlay that publishes the endpoint port. The launcher writes
// it next to kit.yaml only when an endpoint address was given.
//
//go:embed endpoint.yaml
var Endpoint string

// Model is the overlay that connects the gateway to a model provider: the
// provider file, the credential file and the one network with a route out. The
// launcher writes it next to kit.yaml only while a provider is configured
// (fartex model set), and removes it again with fartex model remove.
//
//go:embed model.yaml
var Model string

// Podman is the overlay that the launcher adds to the Compose command when the
// container engine is Podman. It replaces the tmpfs owner options that Podman
// refuses (uid and gid) with the Podman option U. Docker never reads it.
//
//go:embed podman.yaml
var Podman string
