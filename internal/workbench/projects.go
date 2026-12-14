package workbench

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type Project struct {
	Name    string `json:"name"`
	Dir     string `json:"dir"`
	Command string `json:"command"`
}

func DefaultConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("find user config directory: %w", err)
	}
	return filepath.Join(dir, "DevDeck", "projects.json"), nil
}

func LoadProjects(path string) ([]Project, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return []Project{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read projects: %w", err)
	}

	var projects []Project
	if err := json.Unmarshal(data, &projects); err != nil {
		return nil, fmt.Errorf("decode projects: %w", err)
	}
	for i := range projects {
		if err := validateProject(projects[i]); err != nil {
			return nil, fmt.Errorf("project %d: %w", i+1, err)
		}
	}
	return projects, nil
}

func SaveProjects(path string, projects []Project) error {
	for i, project := range projects {
		if err := validateProject(project); err != nil {
			return fmt.Errorf("project %d: %w", i+1, err)
		}
	}

	data, err := json.MarshalIndent(projects, "", "  ")
	if err != nil {
		return fmt.Errorf("encode projects: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write projects: %w", err)
	}
	return nil
}

func NewProject(dir, command string) (Project, error) {
	dir = strings.TrimSpace(dir)
	command = strings.TrimSpace(command)
	if dir == "" {
		return Project{}, errors.New("project directory is required")
	}
	if command == "" {
		return Project{}, errors.New("start command is required")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return Project{}, fmt.Errorf("resolve project directory: %w", err)
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return Project{}, fmt.Errorf("open project directory: %w", err)
	}
	if !info.IsDir() {
		return Project{}, errors.New("project path must be a directory")
	}
	return Project{
		Name:    filepath.Base(filepath.Clean(absDir)),
		Dir:     absDir,
		Command: command,
	}, nil
}

func validateProject(project Project) error {
	if strings.TrimSpace(project.Name) == "" {
		return errors.New("project name is required")
	}
	if strings.TrimSpace(project.Dir) == "" {
		return errors.New("project directory is required")
	}
	if strings.TrimSpace(project.Command) == "" {
		return errors.New("start command is required")
	}
	return nil
}
