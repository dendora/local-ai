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
	"strings"
)

// message is one turn of a conversation, as the OpenAI chat API wants it.
type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// runChat is `lai chat <model> ["question"] [-H host]`: one answer, or a REPL without a question.
// The host is the one that has the model (see pickHost).
func runChat(reg *Registry, home string, args []string) error {
	fs := flag.NewFlagSet("chat", flag.ContinueOnError)
	h := hostFlag(fs)
	pos, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return fmt.Errorf(`usage: lai chat <model> ["question"] [-H host]   (no question: a conversation; /reset, /exit)`)
	}
	key, err := chatModel(reg, pos[0])
	if err != nil {
		return err
	}
	question := strings.TrimSpace(strings.Join(pos[1:], " "))
	host, err := modelHost(home, *h, key, kindChat)
	if err != nil {
		return err
	}
	c := &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: loadTimeout}} // a cold load waits for the first byte
	if question != "" {
		_, err := streamChat(c, host.URL, key, []message{{"user", question}}, os.Stdout, os.Stderr)
		return hostErr(host, err)
	}
	st, _ := os.Stdin.Stat()
	interactive := st != nil && st.Mode()&os.ModeCharDevice != 0
	fmt.Fprintf(os.Stderr, "lai: %s on %s; /reset clears the conversation, /exit (or Ctrl-D) ends it\n", key, host.Name)
	return chatREPL(c, host, key, os.Stdin, os.Stdout, os.Stderr, interactive)
}

// chatREPL reads lines from in until EOF or /exit, keeping the conversation; /reset forgets it.
func chatREPL(c *http.Client, host HostEntry, model string, in io.Reader, out, info io.Writer, interactive bool) error {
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
		answer, err := streamChat(c, host.URL, model, history, out, info)
		if err != nil {
			fmt.Fprintln(info, "lai:", hostErr(host, err))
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
		return "", reach(err)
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
