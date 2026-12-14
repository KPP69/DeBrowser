// Package winmgr owns native window operations for multi-instance sync:
// locating a browser window by verified owner PID, reading/applying geometry
// without stealing focus (SetWindowPos + SWP_NOACTIVATE|SWP_NOZORDER|SWP_NOOWNERZORDER),
// applying workspace-coordinate WINDOWPLACEMENT, and tiling windows on a monitor.
package winmgr

import "fmt"

var (
	errNoWindow        = fmt.Errorf("未找到实例的浏览器窗口")
	errAmbiguousWindow = fmt.Errorf("实例存在多个候选窗口，无法唯一确认主窗口")
)

type Rect struct {
	X, Y, Width, Height int32
}

type Point struct {
	X, Y int32
}

const (
	ShowNormal    = 1
	ShowMinimized = 2
	ShowMaximized = 3
)

// Placement mirrors Win32 WINDOWPLACEMENT (NormalRect is in workspace coordinates).
type Placement struct {
	NormalRect  Rect
	MinPosition Point
	MaxPosition Point
	ShowCmd     int32
	Flags       uint32
}

type Monitor struct {
	ID        int
	Primary   bool
	WorkArea  Rect
	DPI       uint32
	DeviceKey string
}

type WindowInfo struct {
	HWND      uintptr
	ClassName string
	Title     string
	Area      int64
}

func PlacementsEqual(a, b Placement) bool              { return a == b }
func GetPlacement(hwnd uintptr) (Placement, error)     { return getPlacement(hwnd) }
func SetPlacement(hwnd uintptr, p Placement) error     { return setPlacement(hwnd, p) }
func WindowScreenRect(hwnd uintptr) (Rect, error)      { return windowScreenRect(hwnd) }
func SetWindowRect(hwnd uintptr, r Rect) error         { return setWindowRect(hwnd, r) }
func WindowOwnerPID(hwnd uintptr) int                  { return windowOwnerPID(hwnd) }
func ListMonitors() ([]Monitor, error)                 { return listMonitors() }
func ListProcessWindows(pid int) ([]WindowInfo, error) { return listProcessWindows(pid) }

// PlanWindowMirror decides how a follower window mirrors the master while
// keeping workspace (WINDOWPLACEMENT) and screen (SetWindowPos) coordinates apart.
func PlanWindowMirror(master Placement, masterScreen Rect, follower Placement) (screen *Rect, placement *Placement) {
	if master.ShowCmd == ShowMinimized {
		return nil, nil
	}
	if master.ShowCmd == ShowNormal && follower.ShowCmd == ShowNormal {
		r := masterScreen
		return &r, nil
	}
	p := master
	return nil, &p
}

// PlanArrange decides how one window reaches a target screen rectangle.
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
