package workbench

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
)

var ErrAlreadyRunning = errors.New("project is already running")
var ErrNotRunning = errors.New("project is not running")

type Manager struct {
	mu       sync.Mutex
	commands map[string]*exec.Cmd
}

func NewManager() *Manager {
	return &Manager{commands: make(map[string]*exec.Cmd)}
}

func (m *Manager) Start(project Project) error {
	if err := validateProject(project); err != nil {
		return err
	}
	cmd := shellCommand(project.Command)
	cmd.Dir = project.Dir

	m.mu.Lock()
	if _, running := m.commands[project.Dir]; running {
		m.mu.Unlock()
		return ErrAlreadyRunning
	}
	if err := cmd.Start(); err != nil {
		m.mu.Unlock()
		return fmt.Errorf("start %s: %w", project.Name, err)
	}
	m.commands[project.Dir] = cmd
	m.mu.Unlock()

	go func() {
		_ = cmd.Wait()
		m.mu.Lock()
		if m.commands[project.Dir] == cmd {
			delete(m.commands, project.Dir)
		}
		m.mu.Unlock()
	}()
	return nil
}

func (m *Manager) Stop(project Project) error {
	m.mu.Lock()
	cmd, running := m.commands[project.Dir]
	m.mu.Unlock()
	if !running {
		return ErrNotRunning
	}
	if err := stopProcess(cmd); err != nil {
		return fmt.Errorf("stop %s: %w", project.Name, err)
	}
	return nil
}

func (m *Manager) IsRunning(project Project) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, running := m.commands[project.Dir]
	return running
}
