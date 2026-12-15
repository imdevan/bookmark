package bookmark

import (
	"bufio"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/template"
	"time"

	"bookmark/internal/adapters/shell"
	"bookmark/internal/domain"
)

var (
	ErrBookmarkNotFound = errors.New("bookmark not found")
	ErrInvalidAlias     = errors.New("invalid alias: must contain only alphanumeric characters, hyphens, and underscores")
	ErrReservedAlias    = errors.New("invalid alias: cannot use shell reserved keywords")
)

// TODO: likely need shell specific reserved lists
var reservedKeywords = map[string]bool{
	"if":       true,
	"then":     true,
	"else":     true,
	"elif":     true,
	"fi":       true,
	"case":     true,
	"esac":     true,
	"for":      true,
	"select":   true,
	"while":    true,
	"until":    true,
	"do":       true,
	"done":     true,
	"in":       true,
	"function": true,
	"time":     true,
	"switch":   true,
	"begin":    true,
	"end":      true,
	"and":      true,
	"or":       true,
	"not":      true,
	"match":    true,
	"loop":     true,
	"def":      true,
	"alias":    true,
	"export":   true,
	"use":      true,
	"let":      true,
	"mut":      true,
	"const":    true,
}

func IsReservedKeyword(alias string) bool {
	return reservedKeywords[strings.ToLower(alias)]
}

// Manager handles bookmark CRUD operations.
type Manager struct {
	filePath         string
	shell            string
	navTool          string
	editor           string
	functionAlias    string
	interactiveAlias string
	shellAdapter     *shell.Adapter
}

// NewManager creates a new bookmark manager.
func NewManager(filePath string, shellType string, navTool string, editorCmd string, functionAlias string, interactiveAlias string) *Manager {
	return &Manager{
		filePath:         expandPath(filePath),
		shell:            shellType,
		navTool:          navTool,
		editor:           editorCmd,
		functionAlias:    functionAlias,
		interactiveAlias: interactiveAlias,
		shellAdapter:     shell.New(shellType),
	}
}

// Load reads all bookmarks from the shell script file.
func (m *Manager) Load() ([]domain.Bookmark, error) {
	if _, err := os.Stat(m.filePath); os.IsNotExist(err) {
		return []domain.Bookmark{}, nil
	}

	data, err := os.ReadFile(m.filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read bookmark file: %w", err)
	}

	return m.parseShellScript(string(data))
}

// parseShellScript extracts bookmarks from shell script with embedded metadata.
func (m *Manager) parseShellScript(content string) ([]domain.Bookmark, error) {
	var bookmarks []domain.Bookmark
	var currentBookmark *domain.Bookmark

	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())

		// Skip empty lines and header comments
		if line == "" || strings.HasPrefix(line, "# Generated") || strings.HasPrefix(line, "# Do not") {
			continue
		}

		// Parse metadata comments
		if strings.HasPrefix(line, "# BM:") {
			if currentBookmark != nil {
				bookmarks = append(bookmarks, *currentBookmark)
			}
			currentBookmark = &domain.Bookmark{}

			// Current layout: # BM: alias|path|created|updated|tmux|execute|postscript|file
			// Legacy layout (9 fields) also held the description after path.
			parts := splitMetadata(strings.TrimPrefix(line, "# BM: "))
			if len(parts) == 9 {
				currentBookmark.Description = unescapeMetadataField(parts[2])
				parts = append(parts[:2], parts[3:]...)
			}
			if len(parts) >= 2 {
				currentBookmark.Alias = unescapeMetadataField(parts[0])
				currentBookmark.Path = unescapeMetadataField(parts[1])
			}
			if len(parts) >= 3 && parts[2] != "" {
				currentBookmark.CreatedAt, _ = time.Parse(time.RFC3339, parts[2])
			}
			if len(parts) >= 4 && parts[3] != "" {
				currentBookmark.UpdatedAt, _ = time.Parse(time.RFC3339, parts[3])
			}
			if len(parts) >= 5 {
				currentBookmark.TmuxWindowName = unescapeMetadataField(parts[4])
			}
			if len(parts) >= 6 {
				currentBookmark.Execute = unescapeMetadataField(parts[5])
			}
			if len(parts) >= 7 {
				currentBookmark.PostJumpScript = unescapeMetadataField(parts[6])
			}
			if len(parts) >= 8 {
				currentBookmark.File = unescapeMetadataField(parts[7])
			}
			continue
		}

		// The description lives in a trailing comment on the alias/function line.
		if currentBookmark != nil && currentBookmark.Description == "" &&
			(strings.HasPrefix(line, "alias ") || strings.HasPrefix(line, "function ")) {
			if desc, ok := trailingComment(line); ok {
				currentBookmark.Description = unescapeMetadataField(desc)
			}
		}
	}

	// Add last bookmark
	if currentBookmark != nil {
		bookmarks = append(bookmarks, *currentBookmark)
	}

	return bookmarks, scanner.Err()
}

// Save writes all bookmarks to the shell script file.
func (m *Manager) Save(bookmarks []domain.Bookmark) error {
	if err := os.MkdirAll(filepath.Dir(m.filePath), 0o755); err != nil {
		return fmt.Errorf("failed to create bookmark directory: %w", err)
	}

	return m.generateShellScript(bookmarks)
}

// generateShellScript creates shell aliases with embedded metadata.
func (m *Manager) generateShellScript(bookmarks []domain.Bookmark) error {
	var script strings.Builder

	script.WriteString("# Generated by bookmark manager\n")
	script.WriteString("# Do not edit manually - changes will be overwritten\n")

	// Add function wrapper if enabled
	if m.functionAlias != "" && m.functionAlias != "false" {
		functionName := "bookmark"
		if m.functionAlias != "true" {
			functionName = m.functionAlias
		}

		script.WriteString(m.generateFunctionWrapper(functionName))
	}

	// Add interactive alias wrapper if enabled
	if m.interactiveAlias != "" && m.interactiveAlias != "false" {
		script.WriteString(m.generateInteractiveWrapper(m.interactiveAlias))
		script.WriteString("\n")
	}

	for _, bm := range bookmarks {
		// Write metadata as comment
		metadata := fmt.Sprintf("# BM: %s|%s|%s|%s|%s|%s|%s|%s\n",
			escapeMetadataField(bm.Alias),
			escapeMetadataField(bm.Path),
			bm.CreatedAt.Format(time.RFC3339),
			bm.UpdatedAt.Format(time.RFC3339),
			escapeMetadataField(bm.TmuxWindowName),
			escapeMetadataField(bm.Execute),
			escapeMetadataField(bm.PostJumpScript),
			escapeMetadataField(bm.File),
		)
		script.WriteString(metadata)

		// Write shell alias/function using adapter
		cmd := m.BuildNavigationCommand(bm)
		aliasStr := m.shellAdapter.FormatAlias(bm.Alias, cmd, escapeMetadataField(bm.Description))
		script.WriteString(aliasStr)
	}

	return os.WriteFile(m.filePath, []byte(script.String()), 0o644)
}

//go:embed templates/function_wrapper.tmpl
var functionWrapperTemplate string

//go:embed templates/interactive_wrapper.tmpl
var interactiveWrapperTemplate string

// generateFunctionWrapper creates a shell function that wraps the bookmark command
// and auto-sources the bookmarks file after execution.
func (m *Manager) generateFunctionWrapper(functionName string) string {
	tmpl, err := template.New("function_wrapper").Parse(functionWrapperTemplate)
	if err != nil {
		panic(err)
	}
	var builder strings.Builder
	data := struct {
		Shell        string
		FunctionName string
		FilePath     string
	}{
		Shell:        m.shell,
		FunctionName: functionName,
		FilePath:     m.filePath,
	}
	if err := tmpl.Execute(&builder, data); err != nil {
		panic(err)
	}
	return builder.String()
}

// generateInteractiveWrapper creates a shell function for interactive bookmark navigation.
// This function runs 'bookmark -i' and executes the selected bookmark command.
func (m *Manager) generateInteractiveWrapper(functionName string) string {
	tmpl, err := template.New("interactive_wrapper").Parse(interactiveWrapperTemplate)
	if err != nil {
		panic(err)
	}
	var builder strings.Builder

	targetFunction := "bookmark"
	if m.functionAlias != "" && m.functionAlias != "false" && m.functionAlias != "true" {
		targetFunction = m.functionAlias
	}

	data := struct {
		Shell                 string
		FunctionName          string
		TargetFunction        string
		IsMainFunctionEnabled bool
		FilePath              string
	}{
		Shell:                 m.shell,
		FunctionName:          functionName,
		TargetFunction:        targetFunction,
		IsMainFunctionEnabled: m.functionAlias != "" && m.functionAlias != "false",
		FilePath:              m.filePath,
	}
	if err := tmpl.Execute(&builder, data); err != nil {
		panic(err)
	}
	return builder.String()
}

// BuildNavigationCommand constructs the full command for a bookmark.
// Order: navigate → tmux rename → execute → post-jump → open file
func (m *Manager) BuildNavigationCommand(bm domain.Bookmark) string {
	var parts []string

	// 1. Navigation command (always first)
	navCmd := "cd"
	if m.navTool != "" && m.navTool != "none" {
		navCmd = m.navTool
	}
	parts = append(parts, fmt.Sprintf("%s %s", navCmd, escapeShellArg(bm.Path, m.shell)))

	// 2. Tmux window rename (after navigation)
	if bm.TmuxWindowName != "" {
		parts = append(parts, fmt.Sprintf("tmux rename-window %s", escapeShellArg(bm.TmuxWindowName, m.shell)))
	}

	// 3. Execute command
	if bm.Execute != "" {
		parts = append(parts, bm.Execute)
	}

	// 4. Post-jump script
	if bm.PostJumpScript != "" {
		parts = append(parts, bm.PostJumpScript)
	}

	// 5. Open file in editor (always last)
	if bm.File != "" && m.editor != "" {
		parts = append(parts, fmt.Sprintf("%s %s", m.editor, escapeShellArg(bm.File, m.shell)))
	}

	joinWord := " && "
	if m.shell == "nu" || m.shell == "nushell" {
		joinWord = "; "
	}
	return strings.Join(parts, joinWord)
}

// Add creates or updates a bookmark.
func (m *Manager) Add(bookmark domain.Bookmark) error {
	if !IsValidAlias(bookmark.Alias) {
		return ErrInvalidAlias
	}
	if IsReservedKeyword(bookmark.Alias) {
		return ErrReservedAlias
	}

	bookmarks, err := m.Load()
	if err != nil {
		return err
	}

	now := time.Now()
	bookmark.UpdatedAt = now

	// Check if bookmark exists
	found := false
	for i, b := range bookmarks {
		if b.Alias == bookmark.Alias {
			bookmark.CreatedAt = b.CreatedAt
			bookmarks[i] = bookmark
			found = true
			break
		}
	}

	if !found {
		bookmark.CreatedAt = now
		bookmarks = append(bookmarks, bookmark)
	}

	return m.Save(bookmarks)
}

// Get retrieves a bookmark by alias.
func (m *Manager) Get(alias string) (domain.Bookmark, error) {
	bookmarks, err := m.Load()
	if err != nil {
		return domain.Bookmark{}, err
	}

	for _, b := range bookmarks {
		if b.Alias == alias {
			return b, nil
		}
	}

	return domain.Bookmark{}, ErrBookmarkNotFound
}

// Delete removes a bookmark by alias.
func (m *Manager) Delete(alias string) error {
	bookmarks, err := m.Load()
	if err != nil {
		return err
	}

	found := false
	filtered := make([]domain.Bookmark, 0, len(bookmarks))
	for _, b := range bookmarks {
		if b.Alias != alias {
			filtered = append(filtered, b)
		} else {
			found = true
		}
	}

	if !found {
		return ErrBookmarkNotFound
	}

	return m.Save(filtered)
}

// Exists checks if a bookmark with the given alias exists.
func (m *Manager) Exists(alias string) (bool, error) {
	_, err := m.Get(alias)
	if err == ErrBookmarkNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// GenerateAlias creates an alias from a directory path.
// partLength specifies how many characters to take from each part (default: 1 for first letter only).
func GenerateAlias(path string, separator string, lowercase bool, partLength int) string {
	base := filepath.Base(path)

	// Split on common separators
	parts := strings.FieldsFunc(base, func(r rune) bool {
		return r == '-' || r == '_' || r == ' ' || r == '.'
	})

	if len(parts) == 0 {
		return "bm"
	}

	// Default to 1 if invalid
	if partLength < 1 {
		partLength = 1
	}

	// Take N characters from each part
	var alias strings.Builder
	for i, part := range parts {
		if len(part) > 0 {
			if i > 0 && separator != "" {
				alias.WriteString(separator)
			}

			// Take up to partLength characters from this part
			endIdx := partLength
			if endIdx > len(part) {
				endIdx = len(part)
			}

			partStr := part[:endIdx]
			if lowercase {
				partStr = strings.ToLower(partStr)
			} else {
				partStr = strings.ToUpper(partStr)
			}
			alias.WriteString(partStr)
		}
	}

	return alias.String()
}

func IsValidAlias(alias string) bool {
	if alias == "" {
		return false
	}
	for _, r := range alias {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func expandPath(path string) string {
	if path == "" {
		return path
	}
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, path[2:])
		}
	}
	return os.ExpandEnv(path)
}

// FindBookmarkLine returns the line number where a bookmark alias is defined in the shell script.
func (m *Manager) FindBookmarkLine(alias string) (int, error) {
	data, err := os.ReadFile(m.filePath)
	if err != nil {
		return 0, fmt.Errorf("failed to read bookmark file: %w", err)
	}

	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	lineNum := 0
	foundMetadata := false

	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())

		// Look for the bookmark metadata comment first
		if strings.HasPrefix(line, "# BM:") {
			parts := splitMetadata(strings.TrimPrefix(line, "# BM: "))
			if len(parts) > 0 && unescapeMetadataField(parts[0]) == alias {
				foundMetadata = true
				continue
			}
		}

		// If we found the metadata, the next non-empty line should be the alias/function
		if foundMetadata && line != "" {
			// Check if this line contains the alias definition
			if m.shell == "fish" {
				if strings.HasPrefix(line, "function "+alias) {
					return lineNum, nil
				}
			} else {
				if strings.HasPrefix(line, "alias "+alias+"=") {
					return lineNum, nil
				}
			}
		}
	}

	return 0, ErrBookmarkNotFound
}

func escapeShellArg(arg string, shellType string) string {
	switch shellType {
	case "fish":
		escaped := strings.ReplaceAll(arg, "'", "\\'")
		return fmt.Sprintf("'%s'", escaped)
	case "nu", "nushell":
		escaped := strings.ReplaceAll(arg, "'", "''")
		return fmt.Sprintf("'%s'", escaped)
	default: // bash, zsh, sh
		// Inner arguments use double quotes because the whole command is later
		// wrapped in single quotes by the alias formatter. Escape characters that
		// remain special inside double quotes, but leave `$` alone so stored
		// paths like "$HOME/foo" expand when the alias runs.
		escaped := posixDoubleQuoteEscaper.Replace(arg)
		return fmt.Sprintf("\"%s\"", escaped)
	}
}

var posixDoubleQuoteEscaper = strings.NewReplacer(
	"\\", "\\\\",
	"\"", "\\\"",
	"`", "\\`",
)

func escapeMetadataField(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\n", "\\n")
	s = strings.ReplaceAll(s, "\r", "\\r")
	return s
}

func unescapeMetadataField(s string) string {
	var result strings.Builder
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		if runes[i] == '\\' && i+1 < len(runes) {
			switch runes[i+1] {
			case '\\':
				result.WriteRune('\\')
			case '|':
				result.WriteRune('|')
			case 'n':
				result.WriteRune('\n')
			case 'r':
				result.WriteRune('\r')
			default:
				result.WriteRune('\\')
				result.WriteRune(runes[i+1])
			}
			i++
		} else {
			result.WriteRune(runes[i])
		}
	}
	return result.String()
}

func splitMetadata(s string) []string {
	var parts []string
	var current strings.Builder
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		if runes[i] == '\\' && i+1 < len(runes) && runes[i+1] == '|' {
			current.WriteRune('\\')
			current.WriteRune('|')
			i++
		} else if runes[i] == '|' {
			parts = append(parts, current.String())
			current.Reset()
		} else {
			current.WriteRune(runes[i])
		}
	}
	parts = append(parts, current.String())
	return parts
}

// trailingComment returns the text of a trailing "# comment" on a shell line,
// ignoring any # that appears inside single or double quotes.
func trailingComment(line string) (string, bool) {
	var quote rune
	runes := []rune(line)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case quote == '\'':
			if r == '\'' {
				quote = 0
			}
		case quote == '"':
			if r == '\\' {
				i++
			} else if r == '"' {
				quote = 0
			}
		case r == '\'' || r == '"':
			quote = r
		case r == '#' && i > 0 && (runes[i-1] == ' ' || runes[i-1] == '\t'):
			return strings.TrimSpace(string(runes[i+1:])), true
		}
	}
	return "", false
}
