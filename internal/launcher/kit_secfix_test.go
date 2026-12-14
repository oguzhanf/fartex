package launcher

import (
	"regexp"
	"sort"
	"strings"
	"testing"

	kit "github.com/oguzhanf/fartex/deploy/compose"
)

func kitServices(t *testing.T) *yamlNode {
	t.Helper()
	return mustParse(t, "kit.yaml", kit.Kit).get("services")
}

func secretList(service *yamlNode) string {
	names := []string{}
	if secrets := service.get("secrets"); secrets != nil {
		for _, item := range secrets.list {
			names = append(names, item.scalar)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// Each service gets the password files of its own database account and no other.
func TestKitGivesEachServiceOnlyItsOwnPasswordFile(t *testing.T) {
	root := mustParse(t, "kit.yaml", kit.Kit)
	services := root.get("services")
	expected := map[string]string{
		"ledger":         "db_owner",
		"ledger-init":    "db_agents,db_api,db_collector,db_connectors,db_custody,db_detect,db_owner",
		"connectors":     "broker_key,custody_seed,db_connectors,db_custody,reach_approval_key",
		"gateway":        "gateway_key",
		"agents":         "db_agents,gateway_key",
		"api":            "db_api,reach_approval_key",
		"collector":      "db_collector",
		"detect":         "db_detect",
		"collector-init": "",
		"velociraptor":   "",
	}
	for name, want := range expected {
		if got := secretList(services.get(name)); got != want {
			t.Errorf("%s has the secrets [%s], want [%s]", name, got, want)
		}
	}
	for _, name := range services.keys {
		if _, known := expected[name]; !known {
			t.Errorf("service %s has no decision about secrets", name)
		}
	}
	// The files come from the state directory and the names are the file names.
	secrets := root.get("secrets")
	if secrets == nil || len(secrets.keys) != 11 {
		t.Fatalf("the kit must declare eleven secrets: %+v", secrets)
	}
	for _, name := range []string{"db_owner", "db_api", "db_collector", "db_detect", "db_agents", "gateway_key", "reach_approval_key", "db_connectors", "db_custody", "broker_key", "custody_seed"} {
		if file := secrets.get(name, "file"); file == nil || file.scalar != "./secrets/"+name {
			t.Errorf("secret %s comes from %+v, want ./secrets/%s", name, file, name)
		}
	}
}

// No password is in an environment variable, a command or a URL of the kit.
func TestKitHasNoPasswordInTheEnvironmentOrInAnyUrl(t *testing.T) {
	if strings.Contains(kit.Kit, "FARTEX_DB_PASSWORD}") || strings.Contains(kit.Kit, "${FARTEX_DB_PASSWORD") {
		t.Error("the kit still reads FARTEX_DB_PASSWORD from compose")
	}
	if strings.Contains(kit.Kit, "POSTGRES_PASSWORD:") {
		t.Error("the kit gives the database image a password in an environment variable")
	}
	userOnly := regexp.MustCompile(`^postgresql://(fartex|fartex_api|fartex_collector|fartex_detect|fartex_agents)@ledger:5432/fartex\?sslmode=disable$`)
	services := kitServices(t)
	for _, name := range services.keys {
		env := services.get(name).get("environment")
		if env == nil {
			continue
		}
		for _, key := range env.keys {
			value := env.get(key).scalar
			switch {
			case strings.Contains(strings.ToUpper(key), "PASSWORD"):
				if !strings.Contains(key, "PASSWORD_FILE") || !strings.HasPrefix(value, "/run/secrets/") {
					t.Errorf("%s: %s = %q: a password setting must be a path in /run/secrets", name, key, value)
				}
			case strings.HasPrefix(value, "postgresql://"):
				if !userOnly.MatchString(value) {
					t.Errorf("%s: %s = %q: a database URL names the account and no password", name, key, value)
				}
			}
		}
	}
	// The account of each service.
	for service, want := range map[string]string{"api": "fartex_api", "collector": "fartex_collector", "detect": "fartex_detect", "agents": "fartex_agents"} {
		url := services.get(service).get("environment", "FARTEX_DB_URL")
		if url == nil || !strings.HasPrefix(url.scalar, "postgresql://"+want+"@") {
			t.Errorf("%s connects with %+v, want the account %s", service, url, want)
		}
		file := services.get(service).get("environment", "FARTEX_DB_PASSWORD_FILE")
		if file == nil || file.scalar != "/run/secrets/db_"+strings.TrimPrefix(want, "fartex_") {
			t.Errorf("%s reads its password from %+v", service, file)
		}
	}
	if file := services.get("ledger").get("environment", "POSTGRES_PASSWORD_FILE"); file == nil || file.scalar != "/run/secrets/db_owner" {
		t.Errorf("the ledger image reads its password from %+v", file)
	}
	// The one account that owns the schema is named in ledger-init only.
	for _, name := range services.keys {
		if env := services.get(name).get("environment"); env != nil && name != "ledger-init" && name != "ledger" {
			for _, key := range env.keys {
				if strings.Contains(key, "OWNER") {
					t.Errorf("%s has the owner setting %s", name, key)
				}
			}
		}
	}
}

func TestKitLedgerInitMigratesBeforeTheServicesStart(t *testing.T) {
	services := kitServices(t)
	init := services.get("ledger-init")
	if init == nil {
		t.Fatal("kit.yaml has no ledger-init service")
	}
	if image := init.get("image").scalar; image != services.get("api").get("image").scalar {
		t.Errorf("ledger-init uses %s, the api uses %s: they must be the same image", image, services.get("api").get("image").scalar)
	}
	if command := init.get("command"); command == nil || len(command.list) != 1 || command.list[0].scalar != "migrate" {
		t.Errorf("ledger-init must run the migrate subcommand: %+v", command)
	}
	if restart := init.get("restart"); restart == nil || restart.scalar != "no" {
		t.Error("ledger-init must not restart: it runs once")
	}
	if init.get("healthcheck") != nil || init.get("ports") != nil || init.get("volumes") != nil {
		t.Error("ledger-init is a one-shot step with no health check, no port and no volume")
	}
	if condition := init.get("depends_on", "ledger", "condition"); condition == nil || condition.scalar != "service_healthy" {
		t.Error("ledger-init must wait for a healthy ledger")
	}
	if drop := init.get("cap_drop"); drop == nil || len(drop.list) != 1 || drop.list[0].scalar != "ALL" {
		t.Error("ledger-init must drop every capability")
	}
	if ro := init.get("read_only"); ro == nil || ro.scalar != "true" {
		t.Error("ledger-init needs a read-only root file system")
	}
	owner := init.get("environment", "FARTEX_DB_OWNER_URL")
	if owner == nil || !strings.HasPrefix(owner.scalar, "postgresql://fartex@ledger:5432/") {
		t.Errorf("ledger-init connects as the owner: %+v", owner)
	}
	for _, name := range []string{"api", "collector", "detect"} {
		condition := services.get(name).get("depends_on", "ledger-init", "condition")
		if condition == nil || condition.scalar != "service_completed_successfully" {
			t.Errorf("%s must wait for ledger-init to complete successfully", name)
		}
	}
	for _, name := range []string{"velociraptor", "collector-init"} {
		if services.get(name).get("depends_on", "ledger-init") != nil {
			t.Errorf("%s does not use the ledger and must not wait for ledger-init", name)
		}
	}
}

func TestKitLongRunningServicesRestartHaveAnInitAndLimitProcesses(t *testing.T) {
	services := kitServices(t)
	pids := map[string]string{"ledger": "512", "velociraptor": "512", "api": "256", "collector": "256", "detect": "256", "gateway": "128", "agents": "128", "connectors": "128"}
	for name, want := range pids {
		service := services.get(name)
		if restart := service.get("restart"); restart == nil || restart.scalar != "unless-stopped" {
			t.Errorf("%s: restart = %+v, want unless-stopped", name, restart)
		}
		if init := service.get("init"); init == nil || init.scalar != "true" {
			t.Errorf("%s: init = %+v, want true", name, init)
		}
		if limit := service.get("pids_limit"); limit == nil || limit.scalar != want {
			t.Errorf("%s: pids_limit = %+v, want %s", name, limit, want)
		}
	}
	for _, name := range []string{"ledger-init", "collector-init"} {
		if restart := services.get(name).get("restart"); restart == nil || restart.scalar != "no" {
			t.Errorf("%s: a one-shot step must not restart", name)
		}
	}
	if cpus := services.get("detect").get("cpus"); cpus == nil || cpus.scalar != "${FARTEX_DETECT_CPUS:-4}" {
		t.Errorf("detect: cpus = %+v", cpus)
	}
}

// Every tmpfs has a size and cannot run programs, hold set-id files or hold devices.
func TestKitEveryTmpfsHasASizeAndIsNoexecNosuidNodev(t *testing.T) {
	services := kitServices(t)
	sizes := map[string]string{
		"ledger":         "/run/postgresql=16m,/tmp=64m",
		"collector-init": "/tmp=256m",
		"collector":      "/tmp=256m",
		"velociraptor":   "/tmp=256m",
		"detect":         "/scratch=1152m,/tmp=16m",
		"gateway":        "/run/private=1m,/tmp=8m",
		"agents":         "/run/private=1m,/tmp=8m",
		"connectors":     "/run/private=1m",
	}
	found := 0
	for _, name := range services.keys {
		list := services.get(name).get("tmpfs")
		if list == nil {
			continue
		}
		var got []string
		for _, item := range list.list {
			path, options, _ := strings.Cut(item.scalar, ":")
			flags := strings.Split(options, ",")
			size := ""
			for _, flag := range flags {
				if value, ok := strings.CutPrefix(flag, "size="); ok {
					size = value
				}
			}
			for _, need := range []string{"noexec", "nosuid", "nodev"} {
				if !contains(flags, need) {
					t.Errorf("%s: tmpfs %s lacks %s (%s)", name, path, need, item.scalar)
				}
			}
			if size == "" {
				t.Errorf("%s: tmpfs %s has no size", name, path)
			}
			got = append(got, path+"="+size)
			found++
		}
		sort.Strings(got)
		if want, ok := sizes[name]; !ok || strings.Join(got, ",") != want {
			t.Errorf("%s: tmpfs = %v, want %s", name, got, want)
		}
	}
	if found != 12 {
		t.Errorf("the kit has %d tmpfs mounts, want 12", found)
	}
}

func contains(list []string, item string) bool {
	for _, entry := range list {
		if entry == item {
			return true
		}
	}
	return false
}

func TestKitSaysNoServiceSharesADatabaseRoleAnyMore(t *testing.T) {
	if strings.Contains(kit.Kit, "All services still use one database role") {
		t.Error("the detect comment still says that all services share one database role")
	}
}

func TestDevOverlaysNameTheTestBuild(t *testing.T) {
	for _, file := range []string{"dev-detect.yaml", "dev-short-deadline.yaml"} {
		if source := repoFile(t, "deploy", "compose", file); !strings.Contains(source, "fartextest") {
			t.Errorf("%s does not say that the image must be built with the fartextest tag", file)
		}
	}
}
