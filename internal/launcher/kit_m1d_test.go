package launcher

import (
	"regexp"
	"sort"
	"strings"
	"testing"

	kit "github.com/oguzhanf/fartex/deploy/compose"
)

// networksOf returns the networks of a service. A service with no networks list is
// on the default network of the project.
func networksOf(service *yamlNode) []string {
	if list := service.get("networks"); list != nil && len(list.list) > 0 {
		var names []string
		for _, item := range list.list {
			names = append(names, item.scalar)
		}
		sort.Strings(names)
		return names
	}
	return []string{"default"}
}

func shares(a, b []string) []string {
	var common []string
	for _, x := range a {
		if contains(b, x) {
			common = append(common, x)
		}
	}
	return common
}

// M1d, Task 5: which service can reach what. The matrix is the test: it reads the
// networks of the kit file and the overlay and works out who shares a network with
// whom. Only a service on a network that is not internal has a route out.
func TestKitNetworksGiveEachServiceOnlyItsOwnPeers(t *testing.T) {
	root := mustParse(t, "kit.yaml", kit.Kit)
	services := root.get("services")
	nets := root.get("networks")
	internal := func(name string) bool {
		if name == "default" {
			return false
		}
		n := nets.get(name)
		return n != nil && n.get("internal") != nil && n.get("internal").scalar == "true"
	}
	for _, name := range []string{"gateway", "agents"} {
		if services.get(name) == nil {
			t.Fatalf("kit.yaml has no %s service", name)
		}
	}
	// The gateway is reached by the agents service and by nothing else.
	gatewayNets := networksOf(services.get("gateway"))
	for _, other := range services.keys {
		if other == "gateway" {
			continue
		}
		common := shares(gatewayNets, networksOf(services.get(other)))
		if (other == "agents") != (len(common) > 0) {
			t.Errorf("gateway and %s share networks %v: only agents may share one", other, common)
		}
	}
	// The kit alone gives the gateway and the agents service no route out.
	for _, name := range []string{"gateway", "agents"} {
		for _, n := range networksOf(services.get(name)) {
			if !internal(n) {
				t.Errorf("%s is on network %s, which has a route out", name, n)
			}
		}
	}
	// The agents service reaches the ledger and the gateway and nothing else.
	agentsNets := networksOf(services.get("agents"))
	for _, other := range services.keys {
		if other == "agents" {
			continue
		}
		reach := len(shares(agentsNets, networksOf(services.get(other)))) > 0
		want := other == "ledger" || other == "gateway"
		if reach != want {
			t.Errorf("agents reaches %s = %v, want %v", other, reach, want)
		}
	}
	// The api and the detection service cannot reach the gateway or the agents service.
	for _, name := range []string{"api", "detect", "collector", "velociraptor"} {
		for _, hidden := range []string{"gateway", "agents"} {
			if common := shares(networksOf(services.get(name)), networksOf(services.get(hidden))); len(common) > 0 {
				t.Errorf("%s shares %v with %s", name, common, hidden)
			}
		}
	}
	// The ledger is on the network of the agents service, and stays on the others.
	ledgerNets := networksOf(services.get("ledger"))
	for _, want := range []string{"default", "detect", "agents_db"} {
		if !contains(ledgerNets, want) {
			t.Errorf("the ledger is not on network %s: %v", want, ledgerNets)
		}
	}
	// Network names are fixed, with the project prefix, and are checked by `up`.
	for key, want := range map[string]string{"agents_db": "fartex_agents", "gateway_net": "fartex_gateway"} {
		n := nets.get(key)
		if n == nil || n.get("name") == nil || n.get("name").scalar != want || !internal(key) {
			t.Errorf("network %s must be named %s and be internal: %+v", key, want, n)
		}
	}
}

// The one way out is the egress network of the model overlay. The launcher writes
// the overlay only when a provider is configured, and only the gateway joins it.
func TestModelOverlayGivesOnlyTheGatewayARouteOut(t *testing.T) {
	overlay := mustParse(t, "model.yaml", kit.Model)
	egress := overlay.get("networks", "egress")
	if egress == nil || egress.get("name") == nil || egress.get("name").scalar != "fartex_egress" {
		t.Fatalf("the overlay must define the network egress named fartex_egress: %+v", egress)
	}
	if egress.get("internal") != nil && egress.get("internal").scalar == "true" {
		t.Error("the egress network is internal: it gives no route out")
	}
	services := overlay.get("services")
	if len(services.keys) != 1 || services.keys[0] != "gateway" {
		t.Fatalf("the overlay changes services %v, want only gateway", services.keys)
	}
	gateway := services.get("gateway")
	if nets := networksOf(gateway); strings.Join(nets, ",") != "egress" {
		t.Errorf("the overlay adds the networks %v to the gateway, want egress", nets)
	}
	// The credential is a secret file, never an environment value, and only the
	// gateway gets it.
	if got := secretList(gateway); got != "model_credential" {
		t.Errorf("the overlay gives the gateway the secrets [%s]", got)
	}
	if file := overlay.get("secrets", "model_credential", "file"); file == nil || file.scalar != "./secrets/model_credential" {
		t.Errorf("model_credential comes from %+v", file)
	}
	env := gateway.get("environment")
	for _, key := range env.keys {
		if strings.Contains(strings.ToUpper(key), "CREDENTIAL") && !strings.HasSuffix(key, "_FILE") && !strings.HasSuffix(key, "_SOURCE") {
			t.Errorf("the overlay sets %s: a credential must be a file", key)
		}
	}
	for key, want := range map[string]string{
		"FARTEX_GATEWAY_PROVIDER_FILE":     "/run/model/provider.json",
		"FARTEX_GATEWAY_CREDENTIAL_SOURCE": "/run/secrets/model_credential",
		"FARTEX_GATEWAY_CREDENTIAL_FILE":   "/run/private/model_credential",
	} {
		if v := env.get(key); v == nil || v.scalar != want {
			t.Errorf("overlay %s = %+v, want %s", key, v, want)
		}
	}
	// The provider file holds no secret; it is mounted read only.
	if mounted := mountText(serviceMounts(t, gateway)); mounted != "./model:ro" {
		t.Errorf("the overlay mounts %s into the gateway, want ./model:ro", mounted)
	}
	if strings.Contains(kit.Model, "ports:") {
		t.Error("the model overlay publishes a port")
	}
}

func TestKitGatewayAndAgentsAreHardenedAndLimited(t *testing.T) {
	services := kitServices(t)
	for _, name := range []string{"gateway", "agents"} {
		s := services.get(name)
		if s == nil {
			t.Fatalf("kit.yaml has no %s service", name)
		}
		want := "fartex-" + name + ":${FARTEX_VERSION:?Fartex version is required}"
		if image := s.get("image").scalar; image != want {
			t.Errorf("%s image = %q, want %q", name, image, want)
		}
		checks := map[string]string{"restart": "unless-stopped", "init": "true", "read_only": "true", "pids_limit": "128"}
		for key, value := range checks {
			if got := s.get(key); got == nil || got.scalar != value {
				t.Errorf("%s: %s = %+v, want %s", name, key, got, value)
			}
		}
		if drop := s.get("cap_drop"); drop == nil || len(drop.list) != 1 || drop.list[0].scalar != "ALL" {
			t.Errorf("%s must drop every capability", name)
		}
		if add := s.get("cap_add"); add != nil {
			t.Errorf("%s adds capabilities", name)
		}
		if sec := s.get("security_opt"); sec == nil || len(sec.list) != 1 || sec.list[0].scalar != "no-new-privileges:true" {
			t.Errorf("%s needs no-new-privileges", name)
		}
		for _, key := range []string{"mem_limit", "memswap_limit", "cpus"} {
			if s.get(key) == nil {
				t.Errorf("%s has no %s", name, key)
			}
		}
		if m, w := s.get("mem_limit"), s.get("memswap_limit"); m != nil && w != nil && m.scalar != w.scalar {
			t.Errorf("%s: memswap_limit %s differs from mem_limit %s", name, w.scalar, m.scalar)
		}
		if s.get("ports") != nil {
			t.Errorf("%s publishes a port", name)
		}
		if s.get("privileged") != nil || s.get("network_mode") != nil || s.get("volumes") != nil {
			t.Errorf("%s has privileged, network_mode or a volume", name)
		}
		hc := s.get("healthcheck", "test")
		if hc == nil || len(hc.list) != 3 || hc.list[0].scalar != "CMD" || hc.list[1].scalar != "/app/fartex-"+name || hc.list[2].scalar != "healthcheck" {
			t.Errorf("%s healthcheck = %+v", name, hc)
		}
		// The private directory for the 0400 copy of the key (see procsec.InstallPrivateCopy).
		found := false
		for _, item := range s.get("tmpfs").list {
			if strings.HasPrefix(item.scalar, "/run/private:") {
				found = strings.Contains(item.scalar, "uid=65532") && strings.Contains(item.scalar, "gid=65532") && strings.Contains(item.scalar, "mode=0700")
			}
		}
		if !found {
			t.Errorf("%s needs a private tmpfs /run/private owned by 65532 with mode 0700", name)
		}
	}
}

func TestKitGatewayListensOnItsServiceAddressAndHoldsNoSecretInTheEnvironment(t *testing.T) {
	services := kitServices(t)
	gw := services.get("gateway").get("environment")
	if v := gw.get("FARTEX_GATEWAY_ADDR"); v == nil || v.scalar != "0.0.0.0:7790" {
		t.Errorf("FARTEX_GATEWAY_ADDR = %+v: the gateway must say its listen address", v)
	}
	if v := gw.get("FARTEX_GATEWAY_KEY_SOURCE"); v == nil || v.scalar != "/run/secrets/gateway_key" {
		t.Errorf("FARTEX_GATEWAY_KEY_SOURCE = %+v", v)
	}
	if v := gw.get("FARTEX_GATEWAY_KEY_FILE"); v == nil || v.scalar != "/run/private/gateway_key" {
		t.Errorf("FARTEX_GATEWAY_KEY_FILE = %+v", v)
	}
	ag := services.get("agents").get("environment")
	for key, want := range map[string]string{
		"FARTEX_DB_URL":             "postgresql://fartex_agents@ledger:5432/fartex?sslmode=disable",
		"FARTEX_DB_PASSWORD_FILE":   "/run/secrets/db_agents",
		"FARTEX_GATEWAY_URL":        "http://gateway:7790",
		"FARTEX_GATEWAY_KEY_SOURCE": "/run/secrets/gateway_key",
		"FARTEX_GATEWAY_KEY_FILE":   "/run/private/gateway_key",
	} {
		if v := ag.get(key); v == nil || v.scalar != want {
			t.Errorf("agents %s = %+v, want %s", key, v, want)
		}
	}
	// No environment value of the gateway or the agents service looks like a secret:
	// a long run of hex digits or a key-shaped token.
	secretShape := regexp.MustCompile(`[0-9a-fA-F]{32,}|sk-[A-Za-z0-9_-]{10,}`)
	for _, name := range []string{"gateway", "agents"} {
		env := services.get(name).get("environment")
		for _, key := range env.keys {
			if secretShape.MatchString(env.get(key).scalar) {
				t.Errorf("%s: %s holds something shaped like a secret", name, key)
			}
		}
	}
	// The production kit never sets the fake provider and the production image is
	// built without its build tag.
	if strings.Contains(kit.Kit, "FAKE_SCRIPT") || strings.Contains(kit.Model, "FAKE_SCRIPT") {
		t.Error("a kit file sets a fake script")
	}
	for _, dockerfile := range []string{"gateway", "agents"} {
		text := repoFile(t, "build", dockerfile+".Dockerfile")
		if !regexp.MustCompile(`(?m)^ARG GOTAGS=$`).MatchString(text) {
			t.Errorf("build/%s.Dockerfile must default GOTAGS to empty", dockerfile)
		}
		if strings.Contains(text, "ENV GOTAGS") || regexp.MustCompile(`(?m)^ARG GOTAGS=\S`).MatchString(text) {
			t.Errorf("build/%s.Dockerfile sets a build tag by default", dockerfile)
		}
	}
}

func TestKitSecretsOfTheGatewayAndTheAgents(t *testing.T) {
	root := mustParse(t, "kit.yaml", kit.Kit)
	services := root.get("services")
	for name, want := range map[string]string{
		"gateway": "gateway_key",
		"agents":  "db_agents,gateway_key",
	} {
		if got := secretList(services.get(name)); got != want {
			t.Errorf("%s has the secrets [%s], want [%s]", name, got, want)
		}
	}
	for _, name := range []string{"gateway_key", "db_agents"} {
		if file := root.get("secrets", name, "file"); file == nil || file.scalar != "./secrets/"+name {
			t.Errorf("secret %s comes from %+v", name, file)
		}
	}
	// Only the agents service has the investigator database password, and only
	// ledger-init sets it.
	for _, name := range services.keys {
		has := strings.Contains(","+secretList(services.get(name))+",", ",db_agents,")
		if has != (name == "agents" || name == "ledger-init") {
			t.Errorf("%s has db_agents = %v", name, has)
		}
		if gk := strings.Contains(","+secretList(services.get(name))+",", ",gateway_key,"); gk != (name == "agents" || name == "gateway") {
			t.Errorf("%s has gateway_key = %v", name, gk)
		}
	}
	if v := services.get("ledger-init").get("environment", "FARTEX_ROLE_PASSWORD_FILE_AGENTS"); v == nil || v.scalar != "/run/secrets/db_agents" {
		t.Errorf("ledger-init does not set the password of fartex_agents: %+v", v)
	}
}

func TestKitStartOrderOfTheGatewayAndTheAgents(t *testing.T) {
	services := kitServices(t)
	for _, dep := range []string{"ledger", "ledger-init", "gateway"} {
		want := "service_healthy"
		if dep == "ledger-init" {
			want = "service_completed_successfully"
		}
		if c := services.get("agents").get("depends_on", dep, "condition"); c == nil || c.scalar != want {
			t.Errorf("agents must wait for %s (%s): %+v", dep, want, c)
		}
	}
	if services.get("api").get("depends_on", "gateway") != nil || services.get("api").get("depends_on", "agents") != nil {
		t.Error("the api must start with no gateway or agents service")
	}
}

// The api shows the model status from a folder of non-secret files that the
// launcher writes. It gets that folder read only and nothing else of the model.
func TestKitApiReadsTheModelStatusFolderReadOnly(t *testing.T) {
	services := kitServices(t)
	api := services.get("api")
	if mounted := mountText(serviceMounts(t, api)); mounted != "./model-status:ro,fartex-evidence:rw" && mounted != "fartex-evidence:rw,./model-status:ro" {
		t.Errorf("api mounts %s", mounted)
	}
	if v := api.get("environment", "FARTEX_MODEL_STATUS_DIR"); v == nil || v.scalar != "/run/fartex-model" {
		t.Errorf("FARTEX_MODEL_STATUS_DIR = %+v", v)
	}
	for _, name := range services.keys {
		if name == "api" {
			continue
		}
		for _, m := range serviceMounts(t, services.get(name)) {
			if strings.Contains(m.volume, "model") {
				t.Errorf("%s mounts %s", name, m.volume)
			}
		}
	}
}

func TestDevGatewayOverlayNamesTheFakeBuildAndIsNotInTheLauncher(t *testing.T) {
	source := repoFile(t, "deploy", "compose", "dev-gateway.yaml")
	if !strings.Contains(source, "fartex_fake") {
		t.Error("dev-gateway.yaml does not say that the image must be built with the fartex_fake tag")
	}
	if strings.Contains(kit.Kit, "dev-gateway") || strings.Contains(kit.Model, "FAKE_SCRIPT") {
		t.Error("the launcher files name the development fake")
	}
	root := mustParse(t, "dev-gateway.yaml", source)
	if v := root.get("services", "gateway", "environment", "FARTEX_GATEWAY_FAKE_SCRIPT"); v == nil {
		t.Error("dev-gateway.yaml sets no fake script")
	}
}
