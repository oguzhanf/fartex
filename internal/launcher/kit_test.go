package launcher

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	kit "github.com/oguzhanf/fartex/deploy/compose"
)

// The project has no YAML library and takes no new dependency. kit.yaml and the
// overlays use a small subset of YAML: maps by two-space indentation, "key:
// value" lines, "- item" lists, one-line "[a, b]" lists, and comments. This
// parser reads that subset. It fails on anything else, so a change to the files
// that the parser cannot read breaks the test instead of passing it quietly.

type yamlNode struct {
	scalar string
	list   []yamlNode
	keys   []string
	fields map[string]*yamlNode
}

func (n *yamlNode) get(path ...string) *yamlNode {
	cur := n
	for _, key := range path {
		if cur == nil || cur.fields == nil {
			return nil
		}
		cur = cur.fields[key]
	}
	return cur
}

type yamlLine struct {
	indent int
	text   string
	number int
}

func parseKitYAML(source string) (*yamlNode, error) {
	var lines []yamlLine
	for i, raw := range strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimRight(raw, " \t")
		if body := strings.TrimLeft(trimmed, " "); body == "" || strings.HasPrefix(body, "#") {
			continue
		}
		if strings.Contains(trimmed, "\t") {
			return nil, fmt.Errorf("line %d: a tab", i+1)
		}
		indent := len(trimmed) - len(strings.TrimLeft(trimmed, " "))
		lines = append(lines, yamlLine{indent: indent, text: strings.TrimLeft(trimmed, " "), number: i + 1})
	}
	pos := 0
	node, err := parseBlock(lines, &pos, 0)
	if err != nil {
		return nil, err
	}
	if pos != len(lines) {
		return nil, fmt.Errorf("line %d: not understood", lines[pos].number)
	}
	return node, nil
}

func parseBlock(lines []yamlLine, pos *int, indent int) (*yamlNode, error) {
	if *pos >= len(lines) {
		return &yamlNode{}, nil
	}
	if strings.HasPrefix(lines[*pos].text, "- ") {
		list := &yamlNode{}
		for *pos < len(lines) && lines[*pos].indent == indent && strings.HasPrefix(lines[*pos].text, "- ") {
			list.list = append(list.list, yamlNode{scalar: unquote(strings.TrimPrefix(lines[*pos].text, "- "))})
			*pos++
		}
		return list, nil
	}
	node := &yamlNode{fields: map[string]*yamlNode{}}
	for *pos < len(lines) && lines[*pos].indent == indent {
		line := lines[*pos]
		key, value, ok := strings.Cut(line.text, ":")
		if !ok || strings.HasPrefix(line.text, "- ") {
			return nil, fmt.Errorf("line %d: expected a key", line.number)
		}
		value = strings.TrimSpace(value)
		*pos++
		child := &yamlNode{}
		switch {
		case value == "":
			if *pos < len(lines) && lines[*pos].indent > indent {
				var err error
				child, err = parseBlock(lines, pos, lines[*pos].indent)
				if err != nil {
					return nil, err
				}
			} else if *pos < len(lines) && lines[*pos].indent == indent && strings.HasPrefix(lines[*pos].text, "- ") {
				var err error // a list at the same indent as its key
				child, err = parseBlock(lines, pos, indent)
				if err != nil {
					return nil, err
				}
			}
		case strings.HasPrefix(value, "["):
			if !strings.HasSuffix(value, "]") {
				return nil, fmt.Errorf("line %d: a list on one line must end with ]", line.number)
			}
			inner := strings.TrimSpace(value[1 : len(value)-1])
			if inner != "" {
				for _, item := range splitFlow(inner) {
					child.list = append(child.list, yamlNode{scalar: unquote(strings.TrimSpace(item))})
				}
			}
		case value == "|" || value == ">" || strings.HasPrefix(value, "&") || strings.HasPrefix(value, "*") || strings.HasPrefix(value, "{"):
			return nil, fmt.Errorf("line %d: this YAML feature is not read by the test", line.number)
		default:
			child.scalar = unquote(value)
		}
		if _, dup := node.fields[key]; dup {
			return nil, fmt.Errorf("line %d: %s appears twice", line.number, key)
		}
		node.fields[key] = child
		node.keys = append(node.keys, key)
	}
	return node, nil
}

func splitFlow(text string) []string {
	var out []string
	depth, quote, start := 0, byte(0), 0
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '[' || c == '{':
			depth++
		case c == ']' || c == '}':
			depth--
		case c == ',' && depth == 0:
			out = append(out, text[start:i])
			start = i + 1
		}
	}
	return append(out, text[start:])
}

func unquote(value string) string {
	if len(value) >= 2 && (value[0] == '"' && value[len(value)-1] == '"' || value[0] == '\'' && value[len(value)-1] == '\'') {
		return value[1 : len(value)-1]
	}
	return value
}

func mustParse(t *testing.T, name, source string) *yamlNode {
	t.Helper()
	root, err := parseKitYAML(source)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return root
}

// mount is one entry of a service's volumes list.
type mount struct{ volume, path, mode string }

func serviceMounts(t *testing.T, service *yamlNode) []mount {
	t.Helper()
	var out []mount
	if volumes := service.get("volumes"); volumes != nil {
		for _, item := range volumes.list {
			parts := strings.Split(item.scalar, ":")
			if len(parts) < 2 || len(parts) > 3 {
				t.Fatalf("a volume entry is not understood: %q", item.scalar)
			}
			m := mount{volume: parts[0], path: parts[1], mode: "rw"}
			if len(parts) == 3 {
				m.mode = parts[2]
			}
			out = append(out, m)
		}
	}
	return out
}

func mountText(mounts []mount) string {
	var parts []string
	for _, m := range mounts {
		parts = append(parts, m.volume+":"+m.mode)
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// Security review item 4: which service holds which volume, and how.
func TestKitMountsGiveEachServiceOnlyWhatItNeeds(t *testing.T) {
	root := mustParse(t, "kit.yaml", kit.Kit)
	services := root.get("services")
	if services == nil {
		t.Fatal("kit.yaml has no services")
	}
	got := append([]string(nil), services.keys...)
	sort.Strings(got)
	want := []string{"agents", "api", "collector", "collector-init", "connectors", "detect", "gateway", "ledger", "ledger-init", "velociraptor"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("services = %v, want %v", got, want)
	}
	expected := map[string]string{
		"ledger": "fartex-ledger:rw",
		// The database setup step mounts no volume; it reaches the ledger over the network.
		"ledger-init": "",
		"api":         "./model-status:ro,fartex-collected:ro,fartex-evidence:rw,fartex-import:rw",
		"connectors":  "./connectors.json:ro,fartex-broker:rw,fartex-collected:rw,fartex-restricted:rw",
		// The gateway and the investigator service mount no volume: they get files as
		// secrets and reach the ledger and each other over the network.
		"gateway":        "",
		"agents":         "",
		"velociraptor":   "fartex-vr-config:ro,fartex-vr-data:rw",
		"collector-init": "fartex-collector-keys:rw,fartex-vr-client:rw,fartex-vr-config:rw,fartex-vr-data:rw",
		// The long-running collector reads its keys and writes evidence. It has no
		// access to the server configuration, the server data or the client config.
		"collector": "fartex-collector-keys:ro,fartex-evidence:rw",
		// The detection service reads evidence and never writes it.
		"detect": "fartex-evidence:ro",
	}
	for name, wantMounts := range expected {
		if mounted := mountText(serviceMounts(t, services.get(name))); mounted != wantMounts {
			t.Errorf("%s mounts %s, want %s", name, mounted, wantMounts)
		}
	}
	// Of the fartex services, only the one-shot init service may write the
	// Velociraptor volumes. The Velociraptor server itself writes its own data
	// directory, and nothing else.
	for _, name := range want {
		for _, m := range serviceMounts(t, services.get(name)) {
			switch {
			case m.mode != "rw", name == "collector-init":
			case m.volume == "fartex-vr-data" && name == "velociraptor":
			case m.volume == "fartex-vr-config" || m.volume == "fartex-vr-data" || m.volume == "fartex-vr-client":
				t.Errorf("%s mounts %s writable", name, m.volume)
			}
		}
	}
}

func TestKitInitServiceRunsOnceBeforeTheOthers(t *testing.T) {
	services := mustParse(t, "kit.yaml", kit.Kit).get("services")
	initService := services.get("collector-init")
	if initService == nil {
		t.Fatal("kit.yaml has no collector-init service")
	}
	if image := services.get("collector").get("image").scalar; image != initService.get("image").scalar {
		t.Errorf("collector-init uses %s but collector uses %s: they must be the same image", initService.get("image").scalar, image)
	}
	if command := initService.get("command"); command == nil || len(command.list) != 1 || command.list[0].scalar != "bootstrap" {
		t.Errorf("collector-init must run the bootstrap subcommand: %+v", command)
	}
	if restart := initService.get("restart"); restart == nil || restart.scalar != "no" {
		t.Errorf("collector-init must not restart: it runs once")
	}
	if initService.get("healthcheck") != nil {
		t.Error("collector-init is a one-shot step and needs no health check")
	}
	for _, name := range []string{"velociraptor", "collector"} {
		condition := services.get(name).get("depends_on", "collector-init", "condition")
		if condition == nil || condition.scalar != "service_completed_successfully" {
			t.Errorf("%s must wait for collector-init to complete successfully", name)
		}
	}
	// The collector does not need Velociraptor to be up first, and Velociraptor does
	// not wait for the collector any more.
	if services.get("velociraptor").get("depends_on", "collector") != nil {
		t.Error("velociraptor must not depend on the collector")
	}
}

// Every service keeps the hardening, and only the portal port is published.
func TestKitPublishesOnlyTheLoopbackPortalPort(t *testing.T) {
	services := mustParse(t, "kit.yaml", kit.Kit).get("services")
	published := 0
	for _, name := range services.keys {
		ports := services.get(name).get("ports")
		if ports == nil {
			continue
		}
		for _, p := range ports.list {
			published++
			if !strings.HasPrefix(p.scalar, "127.0.0.1:") {
				t.Errorf("%s publishes %q: only 127.0.0.1 is allowed by default", name, p.scalar)
			}
		}
	}
	if published != 1 || services.get("api").get("ports") == nil {
		t.Errorf("published ports = %d: only the api portal port may be published", published)
	}
	overlay := mustParse(t, "endpoint.yaml", kit.Endpoint).get("services", "velociraptor", "ports")
	if overlay == nil || len(overlay.list) != 1 || !strings.HasPrefix(overlay.list[0].scalar, "${FARTEX_ENDPOINT_BIND") {
		t.Errorf("the endpoint overlay must publish one port on the chosen address: %+v", overlay)
	}
	for _, name := range []string{"collector-init", "collector", "velociraptor", "detect"} {
		service := services.get(name)
		if service.get("user") == nil && name == "velociraptor" {
			t.Errorf("%s has no user", name)
		}
		if service.get("cap_drop") == nil || len(service.get("cap_drop").list) != 1 || service.get("cap_drop").list[0].scalar != "ALL" {
			t.Errorf("%s must drop every capability", name)
		}
		if ro := service.get("read_only"); ro == nil || ro.scalar != "true" {
			t.Errorf("%s must have a read-only root file system", name)
		}
	}
}

func repoFile(t *testing.T, path ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, path...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Security review item 5: the test client gets the client configuration and
// nothing else, and the overlay is not part of the launcher.
func TestDevOverlayMountsOnlyTheClientConfigVolume(t *testing.T) {
	source := repoFile(t, "deploy", "compose", "dev-endpoint.yaml")
	root := mustParse(t, "dev-endpoint.yaml", source)
	client := root.get("services", "dev-endpoint")
	if client == nil {
		t.Fatal("the overlay has no dev-endpoint service")
	}
	if mounted := mountText(serviceMounts(t, client)); mounted != "fartex-vr-client:ro" {
		t.Errorf("the test client mounts %s, want only fartex-vr-client:ro", mounted)
	}
	if strings.Contains(source, "fartex-vr-config") || strings.Contains(source, "fartex-vr-data") || strings.Contains(source, "fartex-collector-keys") {
		t.Error("the overlay must not name the server configuration, the server data or the keys")
	}
	// The overlay is not embedded: the launcher package and the kit package know no such file.
	embed := repoFile(t, "deploy", "compose", "embed.go")
	if strings.Contains(embed, "dev-endpoint") {
		t.Error("deploy/compose/embed.go embeds the development overlay")
	}
	if strings.Contains(kit.Kit, "dev-endpoint") || strings.Contains(kit.Endpoint, "dev-endpoint") {
		t.Error("the kit or the endpoint overlay names the development endpoint")
	}
	// The test-only deadline override is in the overlay and never in the kit.
	if strings.Contains(kit.Kit, "FARTEX_TEST_") || strings.Contains(kit.Endpoint, "FARTEX_TEST_") {
		t.Error("a test-only setting is in the kit")
	}
}

// Security review item 11: the images are pinned by digest as well as by tag.
func TestImagesAreHeldByDigest(t *testing.T) {
	digest := regexp.MustCompile(`@sha256:[0-9a-f]{64}`)
	services := mustParse(t, "kit.yaml", kit.Kit).get("services")
	for _, name := range []string{"ledger", "velociraptor"} {
		if image := services.get(name).get("image").scalar; !digest.MatchString(image) {
			t.Errorf("%s image %q has no digest", name, image)
		}
	}
	for _, dockerfile := range []string{"api", "collector", "launcher", "detect"} {
		text := repoFile(t, "build", dockerfile+".Dockerfile")
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "FROM ") && strings.Contains(line, "golang:") && !digest.MatchString(line) {
				t.Errorf("build/%s.Dockerfile has a Go build image without a digest: %s", dockerfile, line)
			}
		}
	}
}

// M1c: the detection service handles hostile event logs with a parser that is
// not written by fartex. It gets the least that it can work with.
func TestKitDetectServiceIsHardenedAndReachesOnlyTheLedger(t *testing.T) {
	root := mustParse(t, "kit.yaml", kit.Kit)
	detect := root.get("services", "detect")
	if detect == nil {
		t.Fatal("kit.yaml has no detect service")
	}
	if ports := detect.get("ports"); ports != nil {
		t.Errorf("the detect service publishes ports: %+v", ports)
	}
	if user := detect.get("user"); user == nil || user.scalar != "65532:65532" {
		t.Errorf("the detect service must run as 65532:65532: %+v", user)
	}
	if ro := detect.get("read_only"); ro == nil || ro.scalar != "true" {
		t.Error("the detect service needs a read-only root file system")
	}
	if drop := detect.get("cap_drop"); drop == nil || len(drop.list) != 1 || drop.list[0].scalar != "ALL" {
		t.Error("the detect service must drop every capability")
	}
	if detect.get("cap_add") != nil {
		t.Error("the detect service must not add capabilities")
	}
	if opt := detect.get("security_opt"); opt == nil || len(opt.list) != 1 || opt.list[0].scalar != "no-new-privileges:true" {
		t.Error("the detect service needs no-new-privileges")
	}
	if privileged := detect.get("privileged"); privileged != nil {
		t.Error("the detect service must not be privileged")
	}
	// Scratch is a size-limited tmpfs, owned by the runtime user and private to it.
	var scratch string
	for _, item := range detect.get("tmpfs").list {
		if strings.HasPrefix(item.scalar, "/scratch") {
			scratch = item.scalar
		}
	}
	for _, want := range []string{"size=", "uid=65532", "gid=65532", "mode=0700"} {
		if !strings.Contains(scratch, want) {
			t.Errorf("the scratch tmpfs %q lacks %s", scratch, want)
		}
	}
	// A memory limit, with no swap beyond it, and a limit on processes.
	limit, swap := detect.get("mem_limit"), detect.get("memswap_limit")
	if limit == nil || swap == nil || limit.scalar != swap.scalar || limit.scalar == "" {
		t.Errorf("mem_limit %+v and memswap_limit %+v must be set and equal", limit, swap)
	}
	if detect.get("pids_limit") == nil {
		t.Error("the detect service needs a pids_limit")
	}
	// The database settings are its own.
	if url := detect.get("environment", "FARTEX_DB_URL"); url == nil || !strings.Contains(url.scalar, "@ledger:5432/") {
		t.Errorf("the detect service needs its own FARTEX_DB_URL: %+v", url)
	}
	if dep := detect.get("depends_on", "ledger", "condition"); dep == nil || dep.scalar != "service_healthy" {
		t.Error("the detect service waits for a healthy ledger")
	}
	if detect.get("healthcheck", "test") == nil {
		t.Error("the detect service needs a health check")
	}

	// Networks: detect sits only on the detect network, which is internal; the ledger
	// is on it, and no other service is.
	if nets := detect.get("networks"); nets == nil || len(nets.list) != 1 || nets.list[0].scalar != "detect" {
		t.Errorf("the detect service must be on the detect network only: %+v", nets)
	}
	network := root.get("networks", "detect")
	if network == nil || network.get("internal") == nil || network.get("internal").scalar != "true" {
		t.Errorf("the detect network must be internal: %+v", network)
	}
	if name := network.get("name"); name == nil || name.scalar != "fartex_detect" {
		t.Errorf("the detect network has a fixed name, fartex_detect: %+v", name)
	}
	onDetect := []string{}
	for _, name := range root.get("services").keys {
		if nets := root.get("services", name).get("networks"); nets != nil {
			for _, n := range nets.list {
				if n.scalar == "detect" {
					onDetect = append(onDetect, name)
				}
			}
		}
	}
	sort.Strings(onDetect)
	if strings.Join(onDetect, ",") != "detect,ledger" {
		t.Errorf("the services on the detect network = %v, want detect and ledger", onDetect)
	}
	// The ledger stays on the default network, so the other services reach it.
	foundDefault := false
	for _, n := range root.get("services", "ledger", "networks").list {
		foundDefault = foundDefault || n.scalar == "default"
	}
	if !foundDefault {
		t.Error("the ledger must stay on the default network")
	}
	// The image is the fartex-detect image of this version.
	if image := detect.get("image").scalar; image != "fartex-detect:${FARTEX_VERSION:?Fartex version is required}" {
		t.Errorf("detect image = %q", image)
	}
}

// The development overlay that slows a run down is not part of the kit.
func TestDetectDevOverlayIsNotInTheKit(t *testing.T) {
	source := repoFile(t, "deploy", "compose", "dev-detect.yaml")
	root := mustParse(t, "dev-detect.yaml", source)
	if root.get("services", "detect", "environment", "FARTEX_TEST_BATCH_SIZE") == nil {
		t.Error("the overlay does not set the test batch size")
	}
	if strings.Contains(repoFile(t, "deploy", "compose", "embed.go"), "dev-detect") {
		t.Error("deploy/compose/embed.go embeds the development overlay")
	}
	if strings.Contains(kit.Kit, "FARTEX_TEST_") || strings.Contains(kit.Kit, "dev-detect") {
		t.Error("the kit holds a test-only setting")
	}
}
