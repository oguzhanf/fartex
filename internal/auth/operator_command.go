package auth

import "strings"

// OperatorCommand carries the arguments shared by the launcher and Kit API binary.
type OperatorCommand struct {
	Action       string
	Name         string
	ID           string
	Investigator bool
	Approver     bool
	Admin        bool
}

func ParseOperatorCommand(args []string) (OperatorCommand, bool) {
	if len(args) == 0 {
		return OperatorCommand{}, false
	}
	command := OperatorCommand{Action: args[0]}
	switch command.Action {
	case "list":
		return command, len(args) == 1
	case "link", "disable":
		if len(args) == 2 && args[1] != "" && !strings.HasPrefix(args[1], "-") {
			command.ID = args[1]
			return command, true
		}
	case "add":
		flags := map[string]*bool{"--investigator": &command.Investigator, "--approver": &command.Approver, "--admin": &command.Admin}
		for _, arg := range args[1:] {
			if flag, ok := flags[arg]; ok {
				if *flag {
					return OperatorCommand{}, false
				}
				*flag = true
				continue
			}
			if command.Name != "" || arg == "" || strings.HasPrefix(arg, "-") {
				return OperatorCommand{}, false
			}
			command.Name = arg
		}
		return command, command.Investigator || command.Approver
	}
	return OperatorCommand{}, false
}
