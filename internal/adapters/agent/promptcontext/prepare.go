package promptcontext

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/presentation/prompt"
)

const DefaultMaxContextBytes = 16 * 1024

type Options struct {
	ProfileStateDir string
	CWD             string
	Prompt          string
	Identity        *prompt.AgentBotIdentity
	MaxContextBytes int
}

type Result struct {
	Prompt            string
	Instructions      string
	OriginalBytes     int
	ExternalizedBytes int
	ContextBytes      int
}

// Prepare keeps user text intact and stores complete auxiliary payloads before
// replacing large sections with references. Files remain available on resume.
func Prepare(opts Options) (Result, error) {
	result := Result{Prompt: opts.Prompt, Instructions: prompt.BuildBridgeSystemPrompt(opts.Identity), OriginalBytes: len(opts.Prompt)}
	root, err := resourceRoot(opts)
	if err != nil {
		return result, err
	}
	paths := map[string]string{}
	for name, body := range prompt.ProtocolFiles() {
		path, err := saveContent(root, name, []byte(body))
		if err != nil {
			return result, err
		}
		paths[name] = path
	}
	result.Instructions = prompt.RuntimeSystemPrompt(opts.Identity, paths["cards.txt"], paths["oauth.txt"])
	if !strings.HasPrefix(opts.Prompt, "<bridge_context>\n") {
		return result, nil
	}
	result.Prompt = removeDefaultInstructions(result.Prompt)
	budget := opts.MaxContextBytes
	if budget <= 0 {
		budget = DefaultMaxContextBytes
	}
	if budget < 4096 {
		budget = 4096
	}
	tags := []string{"quoted_messages", "forwarded_messages", "interactive_cards", "comment_context"}
	count := 0
	for _, tag := range tags {
		if _, _, _, ok := section(result.Prompt, tag); ok {
			count++
		}
	}
	if count == 0 {
		return result, nil
	}
	allowance := budget / count
	for _, tag := range tags {
		start, end, body, ok := section(result.Prompt, tag)
		if !ok {
			continue
		}
		if !json.Valid([]byte(body)) {
			return Result{}, fmt.Errorf("invalid %s JSON", tag)
		}
		if len(body) > allowance {
			path, err := saveContent(root, "context.json", []byte(body))
			if err != nil {
				return Result{}, err
			}
			preview := utf8Prefix(body, 512)
			var ref []byte
			for {
				ref, err = json.Marshal(map[string]any{"contentFile": path, "bytes": len(body), "preview": preview})
				if err != nil {
					return Result{}, err
				}
				if len(ref) <= allowance || preview == "" {
					break
				}
				preview = utf8Prefix(preview, len(preview)/2)
			}
			result.ExternalizedBytes += len(body)
			body = string(ref)
			result.Prompt = result.Prompt[:start] + body + result.Prompt[end:]
		}
		result.ContextBytes += len(body)
	}
	return result, nil
}

func resourceRoot(opts Options) (string, error) {
	root := opts.ProfileStateDir
	if root == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		hash := sha256.Sum256([]byte(opts.CWD))
		root = filepath.Join(cache, "lark-channel-bridge", hex.EncodeToString(hash[:8]))
	}
	return filepath.Abs(filepath.Join(root, "prompt-resources"))
}

func saveContent(root, name string, body []byte) (string, error) {
	hash := sha256.Sum256(body)
	dir := filepath.Join(root, hex.EncodeToString(hash[:]))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if old, err := os.ReadFile(path); err == nil && string(old) == string(body) {
		return path, nil
	}
	file, err := os.CreateTemp(dir, ".write-")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(body)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}

func section(text, tag string) (int, int, string, bool) {
	start := strings.Index(text, "<"+tag+">\n")
	if start < 0 {
		return 0, 0, "", false
	}
	start += len(tag) + 3
	end := strings.Index(text[start:], "\n</"+tag+">")
	if end < 0 {
		return 0, 0, "", false
	}
	end += start
	return start, end, text[start:end], true
}

func removeDefaultInstructions(text string) string {
	start, end, body, ok := section(text, "bridge_instructions")
	if !ok {
		return text
	}
	var instructions []string
	if json.Unmarshal([]byte(body), &instructions) != nil {
		return text
	}
	var kept []string
	for _, instruction := range instructions {
		found := false
		for _, builtin := range prompt.DefaultAgentInstructions {
			found = found || instruction == builtin
		}
		if !found {
			kept = append(kept, instruction)
		}
	}
	if len(kept) == len(instructions) {
		return text
	}
	if len(kept) == 0 {
		return strings.Replace(text, "<bridge_instructions>\n"+body+"\n</bridge_instructions>\n\n", "", 1)
	}
	raw, _ := json.Marshal(kept)
	return text[:start] + string(raw) + text[end:]
}

func utf8Prefix(text string, size int) string {
	if len(text) <= size {
		return text
	}
	for size > 0 && !utf8.RuneStart(text[size]) {
		size--
	}
	return text[:size]
}
