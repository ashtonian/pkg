//go:build integration

package main

import (
	"io"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The README's walkthrough is a setup block, then steps: a bash block of
// one curl command whose trailing comment is the status it answers, and a
// json block of the body it answers. TestWalkthrough runs it as written on
// every database: the setup's server through run, as the binary runs, its
// tokens through the token command, then each step in order against that
// server, its status and body held to the README's.
func TestWalkthrough(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	require.NoError(t, err)
	w := parseWalkthrough(t, string(readme))
	eachBackend(t, func(t *testing.T, b backend) {
		srv := serveRun(t, b.config(t), onAnyPort(t, w.serve)...)
		vars := map[string]string{"API": "http://" + srv.addr}
		for _, name := range slices.Sorted(maps.Keys(w.tokens)) {
			vars[name] = mintThroughCLI(t, w.tokens[name]...)
		}
		client := &http.Client{Timeout: 10 * time.Second}
		for i, step := range w.steps {
			req := step.request(t, vars)
			res, err := client.Do(req)
			require.NoError(t, err, "step %d", i+1)
			body, err := io.ReadAll(res.Body)
			require.NoError(t, err)
			require.NoError(t, res.Body.Close())
			assert.Equal(t, step.status, res.StatusCode, "step %d: %s", i+1, body)
			assert.JSONEq(t, step.answer, string(body), "step %d", i+1)
		}
		srv.stop(t)
	})
}

// walkthrough is the README's walkthrough: the serve command's arguments,
// the tokens the setup mints by variable, and the steps.
type walkthrough struct {
	serve  []string
	tokens map[string][]string
	steps  []walkthroughStep
}

// walkthroughStep is one curl command, its words with the variables still
// to substitute, and the status and body the README says it answers.
type walkthroughStep struct {
	command string
	status  int
	answer  string
}

// The setup block's lines, each one the test runs as the README means it.
var (
	setupBuild = regexp.MustCompile(`^GOWORK=off go build -o (\S+) \.$`)
	setupKey   = regexp.MustCompile(`^export QUARRY_SERVER_AUTH_SIGNING_KEY=\$\(openssl rand -hex 32\)$`)
	setupServe = regexp.MustCompile(`^\./(\S+) (.*) &$`)
	setupAPI   = regexp.MustCompile(`^API=http://(\S+)$`)
	setupToken = regexp.MustCompile(`^([A-Z_]+)=\$\(\./(\S+) token (.*)\)$`)
	fence      = regexp.MustCompile("(?s)```(bash|json)\n(.*?)```")
)

// parseWalkthrough reads the README's Walkthrough section: its first bash
// block is the setup, every other is a step followed by its answer.
func parseWalkthrough(t *testing.T, readme string) walkthrough {
	t.Helper()
	_, section, ok := strings.Cut(readme, "\n## Walkthrough\n")
	require.True(t, ok, "the README has a Walkthrough section")
	section, _, _ = strings.Cut(section, "\n## ")
	blocks := fence.FindAllStringSubmatch(section, -1)
	require.NotEmpty(t, blocks)
	require.Equal(t, "bash", blocks[0][1], "the walkthrough starts with its setup")

	w := walkthrough{tokens: map[string][]string{}}
	binary := ""
	listens := false
	for line := range strings.Lines(blocks[0][2]) {
		line = strings.TrimSpace(line)
		m := matchOf(line)
		switch {
		case line == "":
		case m(setupBuild) != nil:
			binary = m(setupBuild)[1]
		case m(setupKey) != nil:
			t.Setenv("QUARRY_SERVER_AUTH_SIGNING_KEY", testSigningKey)
		case m(setupServe) != nil:
			require.Equal(t, binary, m(setupServe)[1], "the setup serves the binary it builds")
			w.serve = words(t, m(setupServe)[2], nil)
		case m(setupAPI) != nil:
			listens = slices.Contains(w.serve, m(setupAPI)[1])
		case m(setupToken) != nil:
			require.Equal(t, binary, m(setupToken)[2], "the setup mints with the binary it builds")
			w.tokens[m(setupToken)[1]] = append([]string{"token"}, words(t, m(setupToken)[3], nil)...)
		default:
			t.Fatalf("the walkthrough's setup runs %q, which TestWalkthrough does not", line)
		}
	}
	require.True(t, listens, "API names the address the server listens on")
	require.NotEmpty(t, w.tokens)

	rest := blocks[1:]
	require.Zero(t, len(rest)%2, "every step has its answer")
	for i := 0; i < len(rest); i += 2 {
		require.Equal(t, "bash", rest[i][1], "a step is a bash block")
		require.Equal(t, "json", rest[i+1][1], "a step's answer is a json block")
		command := strings.TrimSpace(strings.ReplaceAll(rest[i][2], "\\\n", " "))
		require.NotContains(t, command, "\n", "a step is one command: %s", command)
		command, comment, ok := strings.Cut(command, " # ")
		require.True(t, ok, "a step ends with its status as a comment: %s", command)
		status, err := strconv.Atoi(strings.TrimSpace(comment))
		require.NoError(t, err, "the comment is the status: %s", comment)
		w.steps = append(w.steps, walkthroughStep{command: command, status: status, answer: rest[i+1][2]})
	}
	require.NotEmpty(t, w.steps)
	return w
}

func matchOf(line string) func(*regexp.Regexp) []string {
	match := func(re *regexp.Regexp) []string {
		submatch := re.FindStringSubmatch(line)
		return submatch
	}
	return match
}

// request is the request the step's curl command sends, its variables
// substituted from vars. It reads the flags the walkthrough uses: -sS, -X,
// -H and -d, with curl's own defaults: -d sends a POST, as
// application/x-www-form-urlencoded unless a Content-Type header names
// another type.
func (s walkthroughStep) request(t *testing.T, vars map[string]string) *http.Request {
	t.Helper()
	args := words(t, s.command, vars)
	require.Equal(t, "curl", args[0], "a step runs curl: %s", s.command)
	method, target := "", ""
	var body *string
	header := http.Header{}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-sS", "-s", "-S":
		case "-X", "-H", "-d":
			require.Less(t, i+1, len(args), "%s takes a value: %s", arg, s.command)
			i++
			value := args[i]
			switch arg {
			case "-X":
				method = value
			case "-H":
				name, v, ok := strings.Cut(value, ":")
				require.True(t, ok, "a header is name: value: %s", value)
				header.Add(strings.TrimSpace(name), strings.TrimSpace(v))
			case "-d":
				body = &value
			}
		default:
			require.False(t, strings.HasPrefix(arg, "-"), "TestWalkthrough reads no curl flag %s", arg)
			require.Empty(t, target, "a step names one URL: %s", s.command)
			target = arg
		}
	}
	require.NotEmpty(t, target, "a step names its URL: %s", s.command)
	var reader io.Reader
	if body != nil {
		reader = strings.NewReader(*body)
		if method == "" {
			method = http.MethodPost
		}
		contentType := header.Get("Content-Type")
		if contentType == "" {
			header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	}
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(t.Context(), method, target, reader)
	require.NoError(t, err)
	req.Header = header
	return req
}

// words splits line as the shell does the walkthrough's commands: words
// apart at blanks, '…' literal, "…" and bare text with $NAME and ${NAME}
// substituted from vars, a backslash escaping the next character. A
// variable vars does not hold fails the test; with vars nil, a line may
// substitute none.
func words(t *testing.T, line string, vars map[string]string) []string {
	t.Helper()
	var out []string
	var word strings.Builder
	inWord := false
	expand := func(i int) int {
		name, end := "", i+1
		if end < len(line) && line[end] == '{' {
			brace := strings.IndexByte(line[end:], '}')
			require.Positive(t, brace, "unterminated ${ in %q", line)
			name, end = line[end+1:end+brace], end+brace+1
		} else {
			for end < len(line) && (line[end] == '_' || line[end] >= 'A' && line[end] <= 'Z' || line[end] >= 'a' && line[end] <= 'z' || line[end] >= '0' && line[end] <= '9') {
				end++
			}
			name = line[i+1 : end]
		}
		value, ok := vars[name]
		require.True(t, ok, "%q substitutes $%s, which the walkthrough does not set", line, name)
		word.WriteString(value)
		return end
	}
	for i := 0; i < len(line); {
		c := line[i]
		switch {
		case c == ' ' || c == '\t':
			if inWord {
				out = append(out, word.String())
				word.Reset()
				inWord = false
			}
			i++
		case c == '\'':
			end := strings.IndexByte(line[i+1:], '\'')
			require.GreaterOrEqual(t, end, 0, "unterminated ' in %q", line)
			word.WriteString(line[i+1 : i+1+end])
			inWord = true
			i += end + 2
		case c == '"':
			inWord = true
			i++
			for i < len(line) && line[i] != '"' {
				switch {
				case line[i] == '\\' && i+1 < len(line) && strings.IndexByte(`$"\`, line[i+1]) >= 0:
					word.WriteByte(line[i+1])
					i += 2
				case line[i] == '$':
					i = expand(i)
				default:
					word.WriteByte(line[i])
					i++
				}
			}
			require.Less(t, i, len(line), "unterminated \" in %q", line)
			i++
		case c == '\\' && i+1 < len(line):
			word.WriteByte(line[i+1])
			inWord = true
			i += 2
		case c == '$':
			inWord = true
			i = expand(i)
		default:
			word.WriteByte(c)
			inWord = true
			i++
		}
	}
	if inWord {
		out = append(out, word.String())
	}
	return out
}

// The shell splitting the walkthrough relies on.
func TestWords_SplitsAsTheShellDoes(t *testing.T) {
	vars := map[string]string{"API": "http://h:1", "TOKEN": "v1.a.b"}
	for _, tt := range []struct {
		line string
		want []string
	}{
		{`curl -sS "$API/api/products"`, []string{"curl", "-sS", "http://h:1/api/products"}},
		{`-H "Authorization: Bearer $TOKEN"`, []string{"-H", "Authorization: Bearer v1.a.b"}},
		{`-d '{"filter":{"$is":1}}'`, []string{"-d", `{"filter":{"$is":1}}`}},
		{`a\ b "c\"d" ${API}x`, []string{"a b", `c"d`, "http://h:1x"}},
		{`--tenant acme   --user ana`, []string{"--tenant", "acme", "--user", "ana"}},
	} {
		assert.Equal(t, tt.want, words(t, tt.line, vars), tt.line)
	}
}

// onAnyPort is the serve command's args with --addr on a port the system
// picks, so the test's server takes no fixed port.
func onAnyPort(t *testing.T, args []string) []string {
	t.Helper()
	i := slices.Index(args, "--addr")
	require.True(t, i >= 0 && i+1 < len(args), "the setup names the address: %q", args)
	out := slices.Clone(args)
	out[i+1] = "127.0.0.1:0"
	return out
}
