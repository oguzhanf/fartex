package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/auth"
)

type operatorListEntry struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Investigator bool       `json:"investigator"`
	Approver     bool       `json:"approver"`
	Admin        bool       `json:"admin"`
	DisabledAt   *time.Time `json:"disabled_at"`
}

func (l *Launcher) operatorCommand(ctx context.Context, args []string) int {
	command, ok := auth.ParseOperatorCommand(args)
	if !ok {
		fmt.Fprintln(l.out, "Usage: fartex operator add [--investigator] [--approver] [--admin] [NAME]\n"+
			"       fartex operator list\n"+
			"       fartex operator disable ID\n"+
			"       fartex operator link ID\n"+
			"Choose at least one role when adding an operator.")
		return 2
	}
	home, err := stateHome()
	if err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be located. Set FARTEX_HOME to a valid directory.")
		return 1
	}
	inst, err := loadInstallation(home)
	if err != nil {
		return l.stateError()
	}
	port, ok := l.runningAPIPort(ctx, home, inst)
	if !ok {
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, loginLinkTimeout)
	defer cancel()
	cmd := append([]string{"exec", "-T", "api", "/app/fartex-api", "operator"}, args...)
	result := l.compose(ctx, home, cmd...)
	if result.ok() && l.showOperatorResult(command.Action, port, result.stdout) {
		return 0
	}
	// A failed or unexpected response can contain a one-time token. The
	// container's output must never be copied into diagnostics.
	fmt.Fprintln(l.out, "Fartex could not complete the operator command. Check fartex status and fartex operator list, then try again.")
	return 1
}

func (l *Launcher) showOperatorResult(command string, port int, output string) bool {
	switch command {
	case "add", "link":
		link, ok := signInURL(port, output)
		if !ok {
			return false
		}
		l.printLoginLink(link)
	case "list":
		var operators []operatorListEntry
		if err := json.Unmarshal([]byte(output), &operators); err != nil || operators == nil {
			return false
		}
		for _, operator := range operators {
			if operator.ID == "" || operator.Name == "" {
				return false
			}
		}
		if err := json.NewEncoder(l.out).Encode(operators); err != nil {
			return false
		}
	case "disable":
		if strings.TrimSpace(output) != "" {
			return false
		}
		fmt.Fprintln(l.out, "Operator disabled.")
	}
	return true
}
