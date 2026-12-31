package main

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"time"
	"unicode"

	"harness/agent"
	"harness/config"
	"harness/session"
	"harness/tools"
	"harness/tui"

	"golang.org/x/term"
)

func stdinIsInteractive(f *os.File) bool {
	return f != nil && term.IsTerminal(int(f.Fd()))
}

// Escape terminal control characters at the output boundary. Text redirected
// into a file or another command is still the exact provider output.
type terminalOutput struct{ io.Writer }

func (w terminalOutput) Write(p []byte) (int, error) {
	var safe strings.Builder
	for _, r := range string(p) {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			quoted := strconv.QuoteRuneToASCII(r)
			safe.WriteString(quoted[1 : len(quoted)-1])
		} else {
			safe.WriteRune(r)
		}
	}
	_, err := io.WriteString(w.Writer, safe.String())
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func cliOutput(f *os.File) io.Writer {
	if term.IsTerminal(int(f.Fd())) {
		return terminalOutput{f}
	}
	return f
}

//go:embed system-prompt.md
var systemPromptTemplate string

func builtInPrompt(interactive bool) (string, error) {
	t, err := template.New("system-prompt.md").Parse(systemPromptTemplate)
	if err != nil {
		return "", err
	}
	var prompt strings.Builder
	if err := t.Execute(&prompt, struct{ Interactive bool }{interactive}); err != nil {
		return "", err
	}
	return strings.TrimSpace(prompt.String()), nil
}

func startupPrompt(prompt, instructionsPath string) (string, error) {
	if instructionsPath == "" {
		return prompt, nil
	}
	instructions, err := agent.ReadInstruction(instructionsPath)
	if err != nil {
		return "", fmt.Errorf("instructions_file: could not read %s: %w", instructionsPath, err)
	}
	return prompt + "\n\n" + instructions, nil
}

func main() {
	// Run cleanup before returning a failure status for unsafe CLI persistence.
	exitCode := 0
	defer func() {
		if exitCode != 0 {
			os.Exit(exitCode)
		}
	}()
	// The internal parser worker never loads credentials, configuration, session
	// history, or the interactive interface.
	if len(os.Args) == 2 && os.Args[1] == tools.PDFWorkerArgument {
		os.Exit(tools.RunPDFWorker(os.Stdin, os.Stdout))
	}
	paths, err := config.ResolvePaths()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(os.Args) > 1 {
		switch {
		case len(os.Args) == 2 && os.Args[1] == "--paths":
			if err := json.NewEncoder(os.Stdout).Encode(paths); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		case len(os.Args) == 2 && (os.Args[1] == "--help" || os.Args[1] == "-h"):
			fmt.Println("Usage: arken [--paths | --help | -last]\n--paths prints storage locations without loading credentials or contacting a provider.\nARKEN_HOME selects a portable root; otherwise Arken uses XDG locations.")
			return
		case len(os.Args) == 2 && os.Args[1] == "-last":
			// The piped interface resumes the latest session below.
		default:
			fmt.Fprintln(os.Stderr, "unknown arguments; use arken --help")
			os.Exit(1)
		}
	}

	interactive := stdinIsInteractive(os.Stdin)
	cfgPath := paths.ConfigFile("config.toml")
	cfg, err := config.LoadWithDestination(cfgPath, paths.UserConfig())
	if err != nil {
		if errors.Is(err, config.ErrNoAPIKey) && interactive {
			key, askErr := config.AskAndSaveAPIKeyTo(os.Stdin, os.Stdout, cfgPath, paths.UserConfig(),
				"No OpenRouter API key found.")
			if askErr != nil {
				fmt.Fprintln(os.Stderr, askErr)
				os.Exit(1)
			}
			if key != "" {
				cfgPath = paths.UserConfig()
				cfg, err = config.LoadWithDestination(cfgPath, paths.UserConfig())
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}

	floor := tools.PathFloor(cfg.ProtectedPaths)
	basePrompt, err := builtInPrompt(interactive)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	prompt, err := startupPrompt(basePrompt, cfg.InstructionsFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	store, err := session.NewStore(paths.Sessions())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	searxng := cfg.SearxngURL
	if searxng == "" {
		searxng = "(not configured)"
	}
	reg, err := tools.Default()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	wsTool, stopWebsearch := tools.NewWebsearchToolWithLimitsAndCategories(cfg.SearxngURL, cfg.SearxngService, cfg.WebUserAgent, cfg.WebFetchPrivate, cfg.WebFetchMaxChars, cfg.WebFetchMaxBytes, cfg.WebPDFMaxBytes, strings.Split(cfg.WebSearchCategories, ","), &tools.WebTimeouts{Search: cfg.WebSearchTimeout(), Fetch: cfg.WebFetchTimeout(), PDF: time.Duration(cfg.WebPDFParseTimeoutSeconds) * time.Second}, paths.WebCache())
	if !interactive {
		wsTool = tools.WebSearchOnly(wsTool)
	}
	defer stopWebsearch()
	if err := reg.Register(wsTool); err != nil {
		fmt.Fprintln(os.Stderr, err)
		exitCode = 1
		return
	}

	reg.SetFloor(floor)
	defer reg.Jobs().Close()

	out, errOut := cliOutput(os.Stdout), cliOutput(os.Stderr)
	ag := agent.New(cfg, store, basePrompt, reg, out)
	ag.SetStartupPrompt(prompt)
	ag.SetModelsCachePath(paths.ModelsCache())

	if interactive {
		if err := tui.Run(cfg, store, ag); err != nil {
			fmt.Fprintln(os.Stderr, "arken:", err)
			exitCode = 1
		}
		return
	}

	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	ag.SetPipedMode()
	gate := newPermissionGate(in, out, false)
	reg.SetGate(gate.Check)

	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigc)
	cliCtx, stopCLI := context.WithCancel(context.Background())
	defer stopCLI()
	go func() {
		for {
			select {
			case sig := <-sigc:
				if sig == syscall.SIGTERM {
					stopCLI()
					return
				}
				ag.Interrupt()
			case <-cliCtx.Done():
				return
			}
		}
	}()

	var toolNames []string
	for _, d := range reg.Available() {
		toolNames = append(toolNames, d.Name)
	}
	compactLine := "auto (from model metadata)"
	if cfg.CompactAtTokens > 0 {
		compactLine = fmt.Sprintf("manual, at %d tokens", cfg.CompactAtTokens)
	}
	tempLine := "provider default"
	if t := cfg.TemperatureFor(cfg.DefaultModel); t != nil {
		tempLine = fmt.Sprintf("%.2f", *t)
	}
	promptSource := "built-in"
	if cfg.InstructionsFile != "" {
		promptSource += " + instructions_file"
	}
	keyCommand := "  :key"
	if cfg.CredentialSocket != "" {
		keyCommand = ""
	}
	fmt.Printf(`Arken
  model    %s @ %s
	  temp     %s | cache OpenRouter automatic | searxng %s
  prompt   %s | key %s
  compact  %s
  mode     discuss (piped input)
  tools    %s
  commands :new  :sessions  :title <name>  :img <path>  :imgs  :discuss  :compact  :tokens  :yolo%s  :last  :q
`,
		cfg.DefaultModel, cfg.BaseURL,
		tempLine, searxng,
		promptSource,
		cfg.MaskedKey(),
		compactLine,
		strings.Join(toolNames, ", "), keyCommand,
	)

	var sessID string
	resumeLast := len(os.Args) > 1 && os.Args[1] == "-last"
	if resumeLast {
		meta, err := store.Latest()
		if err != nil {
			fmt.Fprintln(errOut, "resume:", err)
			if meta == nil {
				exitCode = 1
				return
			}
		}
		sessID = meta.ID
		if _, err := ag.EnsureSessionCWD(sessID); err != nil {
			fmt.Fprintln(errOut, "could not restore session folder:", err)
			exitCode = 1
			return
		}
		fmt.Fprintf(out, "[resumed %q (%s) | piped discuss mode]\n", meta.Title, sessID)
	}

	// A pipe's blocking read need not wake when its descriptor is closed by
	// another goroutine. Keep stdin reading off the execution goroutine, so
	// termination can settle work and exit even with the pipe still open.
	awaitingKey := false
	refusedKey := false
	lines := make(chan string)
	go func() {
		defer close(lines)
		for in.Scan() {
			line := in.Text()
			select {
			case lines <- line:
			case <-cliCtx.Done():
				return
			}
		}
	}()
	for {
		if err := store.Unsaved(sessID); err != nil {
			fmt.Fprintln(errOut, "session stopped; recover saved history before continuing:", err)
			exitCode = 1
			return
		}
		if cliCtx.Err() != nil {
			return
		}
		if awaitingKey {
			fmt.Print("Replacement key (empty to cancel): ")
		} else {
			fmt.Print("[discuss] > ")
		}
		var inputLine string
		select {
		case <-cliCtx.Done():
			return
		case line, ok := <-lines:
			if !ok {
				if err := in.Err(); err != nil {
					fmt.Fprintln(errOut, "could not read piped input:", err)
					exitCode = 1
				} else if awaitingKey {
					fmt.Fprintln(errOut, "input ended before the replacement key")
					exitCode = 1
				}
				return
			}
			inputLine = line
		}
		if cliCtx.Err() != nil {
			return
		}
		line := strings.TrimSpace(inputLine)
		if refusedKey {
			refusedKey = false
			// A batch prepared for direct key rotation may contain a
			// credential on this line. Never submit it as a prompt.
			if !strings.HasPrefix(line, ":") {
				if line != "" {
					fmt.Fprintln(errOut, "Skipped possible replacement key.")
				}
				continue
			}
		}
		if awaitingKey {
			awaitingKey = false
			if line == "" {
				fmt.Println("canceled - no key saved")
			} else if err := cfg.UpdateAPIKey(line); err != nil {
				fmt.Fprintln(errOut, err)
			} else {
				ag.SetAPIKey(line)
				fmt.Println("[key in use from next request]")
			}
			continue
		}
		if line == "" {
			continue
		}
		switch {
		case line == ":q" || line == ":quit" || line == ":exit":
			return
		case line == ":new":
			sessID = ""
			fmt.Println("[next message starts a new session in piped discuss mode]")
		case line == ":sessions":
			list, err := store.List()
			if err != nil {
				fmt.Fprintln(errOut, err)
			}
			if len(list) == 0 {
				fmt.Println("(no sessions yet)")
			}
			for i, m := range list {
				if i == 10 {
					fmt.Printf("... and %d more\n", len(list)-10)
					break
				}
				id, ts := m.ID, m.Timestamp
				if len(id) > 8 {
					id = id[:8]
				}
				if len(ts) > 19 {
					ts = ts[:19]
				}
				fmt.Fprintf(out, "  %-8s %s  %s\n", id, ts, m.Title)
			}
		case line == ":tokens":
			if sessID == "" {
				fmt.Println("(no active session yet)")
				continue
			}
			t, err := agent.SessionUsage(store, sessID)
			if err != nil {
				fmt.Fprintln(errOut, err)
				continue
			}
			cache, err := agent.SessionCacheEvidence(store, sessID)
			if err != nil {
				fmt.Fprintln(errOut, err)
				continue
			}
			fmt.Printf("session tokens: input %d (reported cache hits %d) + cache writes %d | output %d | %s\n",
				t.FreshInput+t.CacheRead, t.CacheRead, t.CacheWrite, t.Output, cache.String())
		case line == ":title" || strings.HasPrefix(line, ":title "):
			if sessID == "" {
				fmt.Println("(no active session yet)")
				continue
			}
			name := session.TruncateTitle(strings.TrimPrefix(line, ":title"))
			if name == "" {
				fmt.Println("usage: :title <name>")
				continue
			}
			if err := ag.RenameSession(sessID, name); err != nil {
				fmt.Fprintln(errOut, err)
				continue
			}
			fmt.Printf("[renamed to %q]\n", name)
		case line == ":key":
			if cfg.CredentialSocket != "" {
				fmt.Fprintln(errOut, config.ServiceKeyNotice)
				refusedKey = true
				continue
			}
			fmt.Printf("current key %s\n", cfg.MaskedKey())
			awaitingKey = true
		case line == ":discuss":
			fmt.Println("[piped runs stay in discuss mode]")
		case line == ":yolo":
			fmt.Println("[yolo needs an interactive terminal; piped runs stay restricted]")
		case line == ":compact" || line == ":c":
			if sessID == "" {
				fmt.Println("(no active session yet)")
				continue
			}
			if _, err := ag.CompactNow(cliCtx, sessID); err != nil {
				fmt.Fprintln(errOut, err)
				continue
			}
			fmt.Println("[compacted]")
		case line == ":imgs" || strings.HasPrefix(line, ":imgs "):
			arg := strings.TrimSpace(strings.TrimPrefix(line, ":imgs"))
			switch arg {
			case "", "list":
				pending := ag.PendingImages(sessID)
				if len(pending) == 0 {
					fmt.Println("(no pending images)")
				}
				for i, p := range pending {
					fmt.Printf("  %d  %s\n", i+1, p)
				}
			case "clear":
				ag.ClearImages(sessID)
				fmt.Println("[pending images cleared]")
			default:
				fmt.Println("usage: :imgs [clear]")
			}
		case line == ":img" || strings.HasPrefix(line, ":img "):
			arg := strings.TrimSpace(strings.TrimPrefix(line, ":img"))
			if arg == "" {
				fmt.Println("usage: :img <path-to-image>")
				continue
			}
			if err := ag.AttachImage(sessID, arg); err != nil {
				fmt.Fprintln(errOut, err)
				continue
			}
			fmt.Printf("[attached %s]\n", arg)
		case line == ":last":
			if sessID == "" {
				fmt.Println("(no active session)")
				continue
			}
			tr, err := store.Load(sessID)
			if err != nil {
				fmt.Fprintln(errOut, err)
				continue
			}
			path, err := tr.PathToLeaf()
			if err != nil {
				fmt.Fprintln(errOut, err)
				continue
			}
			found := false
			for i := len(path) - 1; i >= 0; i-- {
				e := path[i]
				if e.Type == session.EntryMessage && e.Message != nil && e.Message.Role == "assistant" && strings.TrimSpace(e.Message.Text) != "" {
					fmt.Fprintln(out, e.Message.Text)
					found = true
					break
				}
			}
			if !found {
				fmt.Println("(no assistant reply yet)")
			}
		case strings.HasPrefix(line, ":"):
			fmt.Printf("unknown command; try :new :sessions :title :img :discuss :compact :yolo%s :last :q\n", keyCommand)
		default:
			var err error
			sessID, err = ag.EnsureSession(sessID, line)
			if err != nil {
				fmt.Fprintln(errOut, err)
				exitCode = 1
				continue
			}
			if err := ag.RunTurn(cliCtx, sessID, line); err != nil {
				fmt.Fprintln(errOut, err)
				// Keep processing later lines, but report any failed turn
				// to the caller even when the pipe ends with :q.
				exitCode = 1
			}
		}
	}
}
