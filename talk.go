package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// message is one turn of a conversation, as the OpenAI chat API wants it.
type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// chatRoute decides where `lai chat` talks to: the server URL, or "" for this machine.
// A model that runs on the PC goes there when host.toml has a server (--local forces this machine, --pc the PC).
func chatRoute(reg *Registry, host Host, key string, pc, local bool) (string, error) {
	if _, ok := reg.Chat[key]; !ok {
		if _, img := reg.Image[key]; img {
			return "", fmt.Errorf("%s is an image model: lai img \"prompt\" --model %s", key, key)
		}
		_, err := reg.Run(key, "")
		return "", err
	}
	switch {
	case pc && local:
		return "", fmt.Errorf("--pc and --local exclude each other")
	case local:
		return "", nil
	case pc:
		if host.Server == "" {
			return "", fmt.Errorf("--pc needs a lai server: set server = \"http://host:%d\" in host.toml", portChat)
		}
		if !reg.runsOnPC(key) {
			return "", fmt.Errorf("%s has no PC settings (it runs on this machine: lai chat %s)", key, key)
		}
		return host.Server, nil
	case host.Server != "" && reg.runsOnPC(key):
		return host.Server, nil
	case !reg.runsOnMac(key):
		return "", fmt.Errorf("%s runs on the PC: set server = \"http://host:%d\" in host.toml (or --local to try it here)", key, portChat)
	}
	return "", nil
}

// runChat is `lai chat <model> ["question"]`: one answer, or a REPL without a question.
func runChat(reg *Registry, home string, args []string) error {
	for _, a := range args {
		name := strings.TrimLeft(a, "-")
		if a == "--" || (strings.HasPrefix(a, "-") && (name == "ctx" || name == "port" || name == "engine" ||
			strings.HasPrefix(name, "ctx=") || strings.HasPrefix(name, "port=") || strings.HasPrefix(name, "engine="))) {
			return fmt.Errorf("lai chat talks to a model and takes no server flags (--ctx, --port, --engine, -- args): use lai serve <model> ...")
		}
	}
	fs := flag.NewFlagSet("chat", flag.ContinueOnError)
	pc := fs.Bool("pc", false, "talk to the PC (lai server in host.toml)")
	local := fs.Bool("local", false, "talk to a server on this machine")
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return fmt.Errorf(`usage: lai chat <model> ["question"] [--pc | --local]   (no question: a conversation; /reset, /exit)`)
	}
	key, question := pos[0], strings.TrimSpace(strings.Join(pos[1:], " "))
	host, err := LoadHost(home)
	if err != nil {
		return err
	}
	server, err := chatRoute(reg, host, key, *pc, *local)
	if err != nil {
		return err
	}
	base := server
	if server == "" {
		base = fmt.Sprintf("http://127.0.0.1:%d", portChat)
		if err := ensureLocalServer(reg, home, key, os.Stderr); err != nil {
			return err
		}
	}
	c := &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: loadTimeout}} // a cold PC load waits for the first byte
	if question != "" {
		_, err := streamChat(c, base, key, []message{{"user", question}}, os.Stdout, os.Stderr)
		return err
	}
	st, _ := os.Stdin.Stat()
	interactive := st != nil && st.Mode()&os.ModeCharDevice != 0
	where := "this machine"
	if server != "" {
		where = strings.TrimPrefix(server, "http://")
	}
	fmt.Fprintf(os.Stderr, "lai: %s on %s; /reset clears the conversation, /exit (or Ctrl-D) ends it\n", key, where)
	return chatREPL(c, base, key, os.Stdin, os.Stdout, os.Stderr, interactive)
}

// ensureLocalServer makes sure a server answers on :15240; when none runs it starts `lai serve <model>`
// (output in ~/.cache/lai/serve.log) and waits until it is healthy. lai stop ends it.
func ensureLocalServer(reg *Registry, home, key string, info io.Writer) error {
	if who := realEnv().PortOwner(portChat); who != "" {
		fmt.Fprintf(info, "lai: using %s on :%d (model %s)\n", who, portChat, runningModel())
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	fmt.Fprintf(info, "lai: no server on :%d, starting lai serve %s (lai stop ends it)\n", portChat, key)
	cmd := exec.Command(exe, "serve", key)
	logf := filepath.Join(home, ".cache", "lai", "serve.log")
	os.MkdirAll(filepath.Dir(logf), 0o755)
	if f, err := os.OpenFile(logf, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644); err == nil {
		defer f.Close()
		cmd.Stdout, cmd.Stderr = f, f
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	if err := waitHealthy(fmt.Sprintf("http://127.0.0.1:%d", portChat), healthTimeout, time.Second, done); err != nil {
		return fmt.Errorf("lai serve %s: %w (see %s)", key, err, logf)
	}
	return nil
}

// chatREPL reads lines from in until EOF or /exit, keeping the conversation; /reset forgets it.
func chatREPL(c *http.Client, base, model string, in io.Reader, out, info io.Writer, interactive bool) error {
	var history []message
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for {
		if interactive {
			fmt.Fprint(info, "> ")
		}
		if !sc.Scan() {
			return sc.Err()
		}
		line := strings.TrimSpace(sc.Text())
		switch line {
		case "":
			continue
		case "/exit":
			return nil
		case "/reset":
			history = nil
			fmt.Fprintln(info, "lai: conversation cleared")
			continue
		}
		history = append(history, message{"user", line})
		answer, err := streamChat(c, base, model, history, out, info)
		if err != nil {
			fmt.Fprintln(info, "lai:", err)
			history = history[:len(history)-1] // the failed question is not part of the conversation
			continue
		}
		history = append(history, message{"assistant", answer})
	}
}

// streamChat sends the conversation to base/v1/chat/completions and prints the answer as it streams in.
// The model's reasoning is not printed while an answer follows; a reply that is only reasoning
// (the thinking used up the budget) prints that instead of nothing. It returns the text to keep in the history.
func streamChat(c *http.Client, base, model string, msgs []message, out, info io.Writer) (string, error) {
	body, _ := json.Marshal(map[string]any{"model": model, "messages": msgs, "stream": true})
	resp, err := c.Post(base+"/v1/chat/completions", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1000))
		var e struct {
			Error any `json:"error"`
		}
		msg := strings.TrimSpace(string(b))
		if json.Unmarshal(b, &e) == nil && e.Error != nil {
			if m, ok := e.Error.(map[string]any); ok {
				msg = fmt.Sprint(m["message"])
			} else {
				msg = fmt.Sprint(e.Error)
			}
		}
		return "", fmt.Errorf("server: %s (HTTP %d)", msg, resp.StatusCode)
	}
	var content, reasoning strings.Builder
	r := bufio.NewReaderSize(resp.Body, 64<<10)
	for {
		line, err := r.ReadString('\n')
		if data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:"); ok {
			data = strings.TrimSpace(data)
			if data == "[DONE]" {
				break
			}
			var ev struct {
				Choices []struct {
					Delta struct {
						Content   string `json:"content"`
						Reasoning string `json:"reasoning_content"`
						Thinking  string `json:"reasoning"`
					} `json:"delta"`
				} `json:"choices"`
			}
			if json.Unmarshal([]byte(data), &ev) == nil && len(ev.Choices) > 0 {
				d := ev.Choices[0].Delta
				if t := d.Reasoning + d.Thinking; t != "" {
					if reasoning.Len() == 0 {
						fmt.Fprintln(info, "lai: thinking ...")
					}
					reasoning.WriteString(t)
				}
				if d.Content != "" {
					content.WriteString(d.Content)
					io.WriteString(out, d.Content)
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				return "", err
			}
			break
		}
	}
	switch {
	case content.Len() > 0:
		if !strings.HasSuffix(content.String(), "\n") {
			fmt.Fprintln(out)
		}
		return content.String(), nil
	case reasoning.Len() > 0:
		fmt.Fprintln(info, "lai: the model gave only its reasoning, no answer; showing it")
		fmt.Fprintln(out, strings.TrimSpace(reasoning.String()))
		return reasoning.String(), nil
	}
	return "", fmt.Errorf("empty reply from %s", base)
}
