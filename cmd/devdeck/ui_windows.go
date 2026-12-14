//go:build windows

package main

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"

	"github.com/2799756/DevDeck/internal/workbench"
)

const (
	windowClass   = "DevDeckMainWindow"
	windowTitle   = "DevDeck"
	wmCreate      = 0x0001
	wmDestroy     = 0x0002
	wmCommand     = 0x0111
	wmClose       = 0x0010
	wsOverlapped  = 0x00CF0000
	wsVisible     = 0x10000000
	wsChild       = 0x40000000
	wsBorder      = 0x00800000
	wsTabStop     = 0x00010000
	wsVScroll     = 0x00200000
	esAutoHScroll = 0x0080
	lbsNotify     = 0x0001
	lbAddString   = 0x0180
	lbGetCurSel   = 0x0188
	lbSetCurSel   = 0x0186
	bnClicked     = 0
	colorWindow   = 5

	idDirectory = 100
	idCommand   = 101
	idProjects  = 102
	idAdd       = 103
	idStart     = 104
	idStop      = 105
	idStatus    = 106
)

var (
	user32           = syscall.NewLazyDLL("user32.dll")
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	registerClassEx  = user32.NewProc("RegisterClassExW")
	createWindowEx   = user32.NewProc("CreateWindowExW")
	defWindowProc    = user32.NewProc("DefWindowProcW")
	getMessage       = user32.NewProc("GetMessageW")
	translateMessage = user32.NewProc("TranslateMessage")
	dispatchMessage  = user32.NewProc("DispatchMessageW")
	sendMessage      = user32.NewProc("SendMessageW")
	setWindowText    = user32.NewProc("SetWindowTextW")
	getWindowText    = user32.NewProc("GetWindowTextW")
	destroyWindow    = user32.NewProc("DestroyWindow")
	postQuitMessage  = user32.NewProc("PostQuitMessage")
	messageBox       = user32.NewProc("MessageBoxW")
	getModuleHandle  = kernel32.NewProc("GetModuleHandleW")
	activeApp        *app
	activeInstance   uintptr
)

type windowClassEx struct {
	size        uint32
	style       uint32
	windowProc  uintptr
	classExtra  int32
	windowExtra int32
	instance    uintptr
	icon        uintptr
	cursor      uintptr
	background  uintptr
	menuName    *uint16
	className   *uint16
	iconSmall   uintptr
}

type message struct {
	window uintptr
	id     uint32
	wParam uintptr
	lParam uintptr
	time   uint32
	point  [2]int32
}

type app struct {
	configPath string
	projects   []workbench.Project
	manager    *workbench.Manager
	window     uintptr
	list       uintptr
	directory  uintptr
	command    uintptr
	status     uintptr
}

func run(configPath string) error {
	projects, err := workbench.LoadProjects(configPath)
	if err != nil {
		return err
	}
	activeApp = &app{
		configPath: configPath,
		projects:   projects,
		manager:    workbench.NewManager(),
	}
	instance, _, callErr := getModuleHandle.Call(0)
	if instance == 0 {
		return fmt.Errorf("get application handle: %v", callErr)
	}
	activeInstance = instance
	className, _ := syscall.UTF16PtrFromString(windowClass)
	title, _ := syscall.UTF16PtrFromString(windowTitle)
	wndProc := syscall.NewCallback(windowProcedure)
	class := windowClassEx{
		size:       uint32(unsafe.Sizeof(windowClassEx{})),
		windowProc: wndProc,
		instance:   instance,
		background: colorWindow + 1,
		className:  className,
	}
	if atom, _, callErr := registerClassEx.Call(uintptr(unsafe.Pointer(&class))); atom == 0 {
		return fmt.Errorf("register window: %v", callErr)
	}
	window, _, callErr := createWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(title)),
		wsOverlapped|wsVisible,
		0x80000000,
		0x80000000,
		720,
		510,
		0,
		0,
		instance,
		0,
	)
	if window == 0 {
		return fmt.Errorf("create window: %v", callErr)
	}
	activeApp.window = window

	var msg message
	for {
		result, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(result) <= 0 {
			break
		}
		translateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}
	return nil
}

func windowProcedure(hwnd, msg, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmCreate:
		activeApp.window = hwnd
		activeApp.createControls()
		activeApp.refreshProjects()
		return 0
	case wmCommand:
		if uintptr(wParam>>16) == bnClicked {
			switch wParam & 0xffff {
			case idAdd:
				activeApp.addProject()
			case idStart:
				activeApp.startSelected()
			case idStop:
				activeApp.stopSelected()
			}
			return 0
		}
	case wmClose:
		destroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		for _, project := range activeApp.projects {
			if activeApp.manager.IsRunning(project) {
				_ = activeApp.manager.Stop(project)
			}
		}
		postQuitMessage.Call(0)
		return 0
	}
	result, _, _ := defWindowProc.Call(hwnd, msg, wParam, lParam)
	return result
}

func (a *app) createControls() {
	a.addControl("STATIC", "Add a local project directory and its start command. Select a project to start or stop it.", 10, 10, 680, 24, 0, 0)
	a.addControl("STATIC", "Project directory", 10, 44, 125, 22, 0, 0)
	a.directory = a.addControl("EDIT", "", 140, 42, 550, 24, wsBorder|wsTabStop|esAutoHScroll, idDirectory)
	a.addControl("STATIC", "Start command", 10, 76, 125, 22, 0, 0)
	a.command = a.addControl("EDIT", "", 140, 74, 430, 24, wsBorder|wsTabStop|esAutoHScroll, idCommand)
	a.addControl("BUTTON", "Add project", 580, 72, 110, 28, wsTabStop, idAdd)
	a.list = a.addControl("LISTBOX", "", 10, 112, 680, 290, wsBorder|wsVScroll|lbsNotify|wsTabStop, idProjects)
	a.addControl("BUTTON", "Start", 10, 414, 100, 30, wsTabStop, idStart)
	a.addControl("BUTTON", "Stop", 120, 414, 100, 30, wsTabStop, idStop)
	a.status = a.addControl("STATIC", "Ready", 10, 456, 680, 24, 0, idStatus)
}

func (a *app) addControl(class, text string, x, y, width, height int, style uintptr, id int) uintptr {
	className, _ := syscall.UTF16PtrFromString(class)
	value, _ := syscall.UTF16PtrFromString(text)
	control, _, _ := createWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(value)),
		wsChild|wsVisible|style,
		uintptr(x),
		uintptr(y),
		uintptr(width),
		uintptr(height),
		a.window,
		uintptr(id),
		activeInstance,
		0,
	)
	return control
}

func (a *app) addProject() {
	dir := strings.TrimSpace(a.controlText(a.directory))
	command := strings.TrimSpace(a.controlText(a.command))
	project, err := workbench.NewProject(dir, command)
	if err != nil {
		a.setStatus(err.Error())
		return
	}
	for _, existing := range a.projects {
		if strings.EqualFold(existing.Dir, project.Dir) {
			a.setStatus("That project directory is already in DevDeck.")
			return
		}
	}
	a.projects = append(a.projects, project)
	if err := workbench.SaveProjects(a.configPath, a.projects); err != nil {
		a.projects = a.projects[:len(a.projects)-1]
		a.setStatus(err.Error())
		return
	}
	a.refreshProjects()
	a.setStatus("Added " + project.Name)
}

func (a *app) startSelected() {
	project, ok := a.selectedProject()
	if !ok {
		a.setStatus("Select a project first.")
		return
	}
	if err := a.manager.Start(project); err != nil {
		a.setStatus(err.Error())
		return
	}
	a.setStatus("Started " + project.Name)
	a.refreshProjects()
}

func (a *app) stopSelected() {
	project, ok := a.selectedProject()
	if !ok {
		a.setStatus("Select a project first.")
		return
	}
	if err := a.manager.Stop(project); err != nil {
		a.setStatus(err.Error())
		return
	}
	a.setStatus("Stopped " + project.Name)
	a.refreshProjects()
}

func (a *app) refreshProjects() {
	sendMessage.Call(a.list, lbSetCurSel, ^uintptr(0), 0)
	// Reset the list content before repopulating it.
	sendMessage.Call(a.list, 0x0184, 0, 0)
	for _, project := range a.projects {
		label := project.Name
		if a.manager.IsRunning(project) {
			label += "  [running]"
		}
		value, _ := syscall.UTF16PtrFromString(label)
		sendMessage.Call(a.list, lbAddString, 0, uintptr(unsafe.Pointer(value)))
	}
	if len(a.projects) > 0 {
		sendMessage.Call(a.list, lbSetCurSel, 0, 0)
	}
}

func (a *app) selectedProject() (workbench.Project, bool) {
	index, _, _ := sendMessage.Call(a.list, lbGetCurSel, 0, 0)
	if int(index) < 0 || int(index) >= len(a.projects) {
		return workbench.Project{}, false
	}
	return a.projects[index], true
}

func (a *app) controlText(control uintptr) string {
	buffer := make([]uint16, 2048)
	length, _, _ := getWindowText.Call(control, uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	return syscall.UTF16ToString(buffer[:length])
}

func (a *app) setStatus(text string) {
	value, _ := syscall.UTF16PtrFromString(text)
	setWindowText.Call(a.status, uintptr(unsafe.Pointer(value)))
}

func reportError(err error) {
	text, _ := syscall.UTF16PtrFromString("DevDeck: " + err.Error())
	title, _ := syscall.UTF16PtrFromString(windowTitle)
	messageBox.Call(0, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), 0x10)
}
