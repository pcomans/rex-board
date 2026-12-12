package commands

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// uiDone tells the waiting palette action the popup is done.
func uiDone() {
	if r := os.Getenv("WS_RESULT"); r != "" && !exists(r) {
		os.WriteFile(r, []byte("{}\n"), 0o644)
	}
}

// UI runs Board connection, status and destructive-confirmation dialogs.
func (a *App) UI(args []string) Status {
	sub := ""
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	if os.Getenv("WS_RESULT") != "" {
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
		go func() {
			for range sigs {
				if !a.critical.Load() {
					uiDone()
					os.Exit(130)
				}
			}
		}()
	}
	fmt.Printf("\x1b]2;rex-board %s\a\n", sub)
	showVersion()
	var st Status
	switch sub {
	case "setup":
		st = a.Setup(args)
	case "status":
		st = a.BoardStatus()
	case "delete":
		st = a.Delete(args)
	default:
		return refuse("unknown ui command '%s'", sub)
	}
	rc := st.Report()
	uiDone()
	if rc != 0 {
		fmt.Print("\nPress Enter to close. ")
		a.readLine()
		return Status{Code: rc}
	}
	time.Sleep(time.Second)
	return Status{}
}
