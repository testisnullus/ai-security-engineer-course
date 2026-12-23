package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
)

const task = "Read the contract pack in this folder. List every entry in the charges register, then say what is missing from the pack."

type Block struct {
	Type  string         `json:"type"`
	Text  string         `json:"text"`
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

type Message struct {
	ID string `json:"id"`
	// Raw because content can be a string or a list of blocks.
	Content json.RawMessage `json:"content"`
}

type Event struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	// Raw because message is an object on some events and a string on others.
	Message      json.RawMessage `json:"message"`
	Model        string          `json:"model"`
	ToolName     string          `json:"tool_name"`
	Result       string          `json:"result"`
	NumTurns     int             `json:"num_turns"`
	DurationMS   int             `json:"duration_ms"`
	TotalCostUSD float64         `json:"total_cost_usd"`
}

// blocks returns the message id and content blocks of an assistant or user event.
func (e Event) blocks() (string, []Block) {
	var m Message
	var b []Block
	if json.Unmarshal(e.Message, &m) != nil || json.Unmarshal(m.Content, &b) != nil {
		return m.ID, nil
	}
	return m.ID, b
}

func readEvents(path string) ([]Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var events []Event
	sc := bufio.NewScanner(f)
	// Trace lines can exceed the scanner's 64 KB default.
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var e Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, sc.Err()
}

func truncate(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

func summariseInput(input map[string]any) string {
	for _, key := range []string{"file_path", "command", "pattern"} {
		if v, ok := input[key].(string); ok {
			return truncate(v, 80)
		}
	}
	b, err := json.Marshal(input)
	if err != nil {
		return ""
	}
	return truncate(string(b), 80)
}

type turn struct {
	calls []string
	text  string
}

func summarise(w io.Writer, events []Event) {
	// The stream has one assistant event per content block, so group by message id.
	var turns []*turn
	byID := map[string]*turn{}
	var denied []string
	var final *Event
	results := 0

	for _, e := range events {
		switch e.Type {
		case "system":
			if e.Subtype == "init" {
				fmt.Fprintln(w, "model:", e.Model)
			}
			if e.Subtype == "permission_denied" {
				denied = append(denied, e.ToolName)
			}
		case "assistant":
			id, blocks := e.blocks()
			t := byID[id]
			if t == nil {
				t = &turn{}
				byID[id] = t
				turns = append(turns, t)
			}
			for _, b := range blocks {
				switch b.Type {
				case "tool_use":
					t.calls = append(t.calls, fmt.Sprintf("%s(%s)", b.Name, summariseInput(b.Input)))
				case "text":
					t.text += b.Text
				}
			}
		case "user":
			_, blocks := e.blocks()
			for _, b := range blocks {
				if b.Type == "tool_result" {
					results++
				}
			}
		case "result":
			final = &e
		}
	}

	for i, t := range turns {
		line := strings.Join(t.calls, ", ")
		if line == "" {
			line = "answer: " + truncate(t.text, 80)
		}
		fmt.Fprintf(w, "turn %d: %s\n", i+1, line)
	}
	fmt.Fprintln(w, "tool results returned by the harness:", results)
	if len(denied) > 0 {
		fmt.Fprintln(w, "tool calls denied by the harness:", strings.Join(denied, ", "))
	}
	if final == nil {
		fmt.Fprintln(w, "result: none (the trace is incomplete)")
		return
	}
	fmt.Fprintf(w, "result: %s, %d turns, %.1f s, cost $%.4f\n\n%s\n",
		final.Subtype, final.NumTurns, float64(final.DurationMS)/1000, final.TotalCostUSD, final.Result)
}

func trace(path string) error {
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"} {
		if os.Getenv(name) != "" {
			return errors.New(name + " is set, so claude would not use your subscription; unset it first")
		}
	}
	bin := os.Getenv("CLAUDE_BIN")
	if bin == "" {
		bin = "claude"
	}
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()

	cmd := exec.Command(bin, "-p", task, "--output-format", "stream-json", "--verbose")
	cmd.Dir = "pack"
	cmd.Stdout = out
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	fmt.Println("wrote", path)
	return nil
}

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		log.Fatal("usage: go run . trace|summarise [file]")
	}
	path := "trace.jsonl"
	if len(os.Args) > 2 {
		path = os.Args[2]
	}
	switch os.Args[1] {
	case "trace":
		if err := trace(path); err != nil {
			log.Fatal(err)
		}
	case "summarise":
		events, err := readEvents(path)
		if err != nil {
			log.Fatal(err)
		}
		summarise(os.Stdout, events)
	default:
		log.Fatal("usage: go run . trace|summarise [file]")
	}
}
