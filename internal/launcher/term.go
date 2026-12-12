package launcher

import (
	"bufio"
	"io"
	"os"
	"strings"
	"sync"
)

// stdinIsTerminal says whether standard input is a terminal. A pipe or a file is not.
func stdinIsTerminal() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

var (
	restoreMu       sync.Mutex
	restoreTerminal = func() {}
)

func setRestore(restore func()) {
	restoreMu.Lock()
	defer restoreMu.Unlock()
	restoreTerminal = restore
}

// hiddenPromptTTY writes the prompt, reads one line from the terminal with the
// echo turned off, and turns the echo on again. The typed text is never written
// anywhere. When the process is interrupted while it waits, restoreTerminal turns
// the echo on again.
func hiddenPromptTTY(out io.Writer, prompt string) (string, error) {
	if _, err := io.WriteString(out, prompt); err != nil {
		return "", err
	}
	restore, err := disableEcho()
	if err != nil {
		return "", err
	}
	setRestore(restore)
	defer func() {
		restore()
		setRestore(func() {})
		io.WriteString(out, "\n")
	}()
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}
