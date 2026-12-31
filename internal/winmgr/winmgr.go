// Package winmgr owns native window operations for multi-instance sync:
// locating a browser window by verified owner PID, reading/applying geometry
// without stealing focus (SetWindowPos + SWP_NOACTIVATE|SWP_NOZORDER|SWP_NOOWNERZORDER),
// applying workspace-coordinate WINDOWPLACEMENT, and tiling windows on a monitor.
package winmgr

import (
	"fmt"
	"strings"
)

var (
	errNoWindow        = fmt.Errorf("未找到实例的浏览器窗口")
	errAmbiguousWindow = fmt.Errorf("实例存在多个候选窗口，无法唯一确认主窗口")
)

// Rect is a window rectangle; whether it is in screen or workspace coordinates
// depends on the API producing or consuming it (never mix the two).
type Rect struct {
	X, Y, Width, Height int32
}

// Point is a 2D coordinate (minimized/maximized position in a Placement).
type Point struct {
	X, Y int32
}

// ShowCmd values mirror Win32 SW_SHOWNORMAL / SW_SHOWMINIMIZED.
const (
	ShowNormal    = 1
	ShowMinimized = 2
)

// Placement mirrors Win32 WINDOWPLACEMENT. NormalRect is in workspace coordinates
// and is only valid with SetPlacement, never SetWindowRect.
type Placement struct {
	NormalRect  Rect
	MinPosition Point
	MaxPosition Point
	ShowCmd     int32
	Flags       uint32
}

// Monitor describes one display's work area in screen coordinates and DPI.
type Monitor struct {
	ID        int
	Primary   bool
	WorkArea  Rect
	DPI       uint32
	DeviceKey string
}

// WindowInfo describes one visible top-level window of a process, used for
// main-window disambiguation.
type WindowInfo struct {
	HWND       uintptr
	ClassName  string
	Title      string
	Area       int64
	Owned      bool
	ToolWindow bool
}

// PlacementsEqual reports whether two Placement values are identical.
func PlacementsEqual(a, b Placement) bool { return a == b }

// GetPlacement reads a window's Win32 WINDOWPLACEMENT (workspace coordinates).
func GetPlacement(hwnd uintptr) (Placement, error) { return getPlacement(hwnd) }

// SetPlacement applies a WINDOWPLACEMENT via SetWindowPlacement (workspace
// coordinates). Used for state changes (maximize/restore); whether Windows
// changes foreground focus is a platform limitation.
func SetPlacement(hwnd uintptr, p Placement) error { return setPlacement(hwnd, p) }

// WindowScreenRect returns a window's bounding rectangle in screen coordinates.
func WindowScreenRect(hwnd uintptr) (Rect, error) { return windowScreenRect(hwnd) }

// SetWindowRect moves/resizes a window to a screen-coordinate rectangle without
// activating it or changing its Z-order (SWP_NOACTIVATE|SWP_NOZORDER|SWP_NOOWNERZORDER).
func SetWindowRect(hwnd uintptr, r Rect) error { return setWindowRect(hwnd, r) }

// SetWindowVisibleRect moves/resizes a window so its visible DWM extended frame
// matches r, eliminating invisible Win10/11 shadow gaps when tiling windows.
func SetWindowVisibleRect(hwnd uintptr, r Rect) error { return setWindowVisibleRect(hwnd, r) }

// WindowMonitorDPI returns the effective DPI of the monitor nearest to hwnd.
func WindowMonitorDPI(hwnd uintptr) uint32 { return windowMonitorDPI(hwnd) }

// FocusWindow grants foreground permission to pid and activates hwnd.
func FocusWindow(hwnd uintptr, pid int) { focusWindow(hwnd, pid) }

// WindowOwnerPID returns the PID owning hwnd, or 0 if the window is invalid.
func WindowOwnerPID(hwnd uintptr) int { return windowOwnerPID(hwnd) }

// ListMonitors enumerates displays with screen-coordinate work areas and DPI.
func ListMonitors() ([]Monitor, error) { return listMonitors() }

// ListProcessWindows returns the visible top-level windows owned by pid.
func ListProcessWindows(pid int) ([]WindowInfo, error) { return listProcessWindows(pid) }

// PlanWindowMirror decides how a follower window mirrors the master without
// clobbering the follower's tiled position or NormalRect:
//   - master minimized is a no-op;
//   - both normal mirrors size only (masterScreen.Width, masterScreen.Height)
//     at followerScreen's current (X, Y), returning nil when size already matches;
//   - any state transition (maximize/restore) mirrors ShowCmd only while
//     preserving the follower's own NormalRect, MinPosition, MaxPosition, and Flags.
func PlanWindowMirror(master Placement, masterScreen Rect, follower Placement, followerScreen Rect) (screen *Rect, placement *Placement) {
	if master.ShowCmd == ShowMinimized {
		return nil, nil
	}
	if master.ShowCmd == ShowNormal && follower.ShowCmd == ShowNormal {
		if masterScreen.Width <= 0 || masterScreen.Height <= 0 {
			return nil, nil
		}
		if followerScreen.Width == masterScreen.Width && followerScreen.Height == masterScreen.Height {
			return nil, nil
		}
		r := Rect{
			X:      followerScreen.X,
			Y:      followerScreen.Y,
			Width:  masterScreen.Width,
			Height: masterScreen.Height,
		}
		return &r, nil
	}
	if master.ShowCmd == follower.ShowCmd {
		return nil, nil
	}
	p := follower
	p.ShowCmd = master.ShowCmd
	return nil, &p
}

// PlanArrange decides how one window reaches a target screen rectangle:
// already normal applies target directly (no-op if equal); maximized/minimized
// restores to normal using its own workspace Placement first, then applies target.
func PlanArrange(current Placement, currentScreen Rect, target Rect) (restore *Placement, screen *Rect) {
	if current.ShowCmd == ShowNormal {
		if currentScreen == target {
			return nil, nil
		}
		r := target
		return nil, &r
	}
	own := current
	own.ShowCmd = ShowNormal
	r := target
	return &own, &r
}

// ArrangeRects splits work into near-equal row-major tiles for n windows.
func ArrangeRects(work Rect, n int) []Rect {
	if n <= 0 {
		return nil
	}
	cols := 1
	for cols*cols < n {
		cols++
	}
	rows := (n + cols - 1) / cols
	out := make([]Rect, 0, n)
	for i := 0; i < n; i++ {
		c, r := int32(i%cols), int32(i/cols)
		x0 := work.X + c*work.Width/int32(cols)
		x1 := work.X + (c+1)*work.Width/int32(cols)
		y0 := work.Y + r*work.Height/int32(rows)
		y1 := work.Y + (r+1)*work.Height/int32(rows)
		out = append(out, Rect{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0})
	}
	return out
}

const chromiumMainWindowClass = "Chrome_WidgetWin_1"

// PickMainWindow uniquely identifies a process's main browser window;
// ambiguous candidates always return an error rather than guessing.
func PickMainWindow(wins []WindowInfo) (uintptr, error) {
	// Exclude owned popups, tool windows, and docked/undocked DevTools windows
	// when primary candidates exist.
	var primary []WindowInfo
	for _, w := range wins {
		if w.Area <= 0 || w.Owned || w.ToolWindow ||
			strings.HasPrefix(w.Title, "DevTools") ||
			strings.HasPrefix(w.Title, "开发者工具") ||
			strings.HasPrefix(w.Title, "开发人员工具") {
			continue
		}
		primary = append(primary, w)
	}
	if len(primary) > 0 {
		wins = primary
	}
	var chromium []WindowInfo
	for _, w := range wins {
		if w.ClassName == chromiumMainWindowClass {
			chromium = append(chromium, w)
		}
	}
	switch {
	case len(chromium) == 1:
		return chromium[0].HWND, nil
	case len(chromium) > 1:
		return 0, errAmbiguousWindow
	case len(wins) == 1:
		return wins[0].HWND, nil
	case len(wins) == 0:
		return 0, errNoWindow
	default:
		return 0, errAmbiguousWindow
	}
}
