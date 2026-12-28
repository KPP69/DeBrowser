//go:build windows

package winmgr

import (
	"fmt"
	"sync"
	"syscall"
	"unsafe"
)

var (
	user32 = syscall.NewLazyDLL("user32.dll")
	shcore = syscall.NewLazyDLL("shcore.dll")
	dwmapi = syscall.NewLazyDLL("dwmapi.dll")

	procEnumWindows              = user32.NewProc("EnumWindows")
	procGetWindowThreadProcessID = user32.NewProc("GetWindowThreadProcessId")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procGetWindowPlacement       = user32.NewProc("GetWindowPlacement")
	procSetWindowPlacement       = user32.NewProc("SetWindowPlacement")
	procGetWindowRect            = user32.NewProc("GetWindowRect")
	procSetWindowPos             = user32.NewProc("SetWindowPos")
	procEnumDisplayMonitors      = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW          = user32.NewProc("GetMonitorInfoW")
	procGetClassNameW            = user32.NewProc("GetClassNameW")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procGetWindow                = user32.NewProc("GetWindow")
	procGetWindowLongPtrW        = user32.NewProc("GetWindowLongPtrW")
	procAllowSetForegroundWindow = user32.NewProc("AllowSetForegroundWindow")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procMonitorFromWindow        = user32.NewProc("MonitorFromWindow")

	procGetDpiForMonitor      = shcore.NewProc("GetDpiForMonitor")
	procDwmGetWindowAttribute = dwmapi.NewProc("DwmGetWindowAttribute")
)

const (
	mdtEffectiveDPI          = 0
	defaultMonitorDPI        = 96
	dwmwaExtendedFrameBounds = 9
	gwOwner                  = 4
	gwlExStyle               = ^uintptr(19) // GWL_EXSTYLE (-20)
	wsExToolWindow           = 0x00000080
	monitorDefaultToNearest  = 2
)

func monitorDPI(hMonitor uintptr) uint32 {
	if procGetDpiForMonitor.Find() == nil {
		var dpiX, dpiY uint32
		hr, _, _ := procGetDpiForMonitor.Call(
			hMonitor,
			uintptr(mdtEffectiveDPI),
			uintptr(unsafe.Pointer(&dpiX)),
			uintptr(unsafe.Pointer(&dpiY)),
		)
		if hr == 0 && dpiX > 0 {
			return dpiX
		}
	}
	return defaultMonitorDPI
}

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

func (r winRect) toRect() Rect {
	return Rect{X: r.Left, Y: r.Top, Width: r.Right - r.Left, Height: r.Bottom - r.Top}
}

func rectToWin(r Rect) winRect {
	return winRect{Left: r.X, Top: r.Y, Right: r.X + r.Width, Bottom: r.Y + r.Height}
}

type winPoint struct {
	X int32
	Y int32
}

// windowPlacement mirrors the Win32 WINDOWPLACEMENT structure
// EXACTLY: length, flags and show command (4 bytes each), the
// minimized and maximized points (8 bytes each) and the
// normal-position rectangle (16 bytes) — 44 bytes in total.
// GetWindowPlacement and SetWindowPlacement validate the
// length, so no extra field may ever be added here.
type windowPlacement struct {
	Length         uint32
	Flags          uint32
	ShowCmd        uint32
	MinPosition    winPoint
	MaxPosition    winPoint
	NormalPosition winRect
}

// Compile-time size guard: this assignment only compiles while
// windowPlacement is exactly 44 bytes.
var _ [unsafe.Sizeof(windowPlacement{})]byte = [44]byte{}

func getPlacement(hwnd uintptr) (Placement, error) {
	wp := windowPlacement{Length: uint32(unsafe.Sizeof(windowPlacement{}))}
	ret, _, err := procGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp)))
	if ret == 0 {
		return Placement{}, fmt.Errorf("读取窗口状态失败：%w", err)
	}
	return Placement{
		NormalRect:  wp.NormalPosition.toRect(),
		MinPosition: Point{X: wp.MinPosition.X, Y: wp.MinPosition.Y},
		MaxPosition: Point{X: wp.MaxPosition.X, Y: wp.MaxPosition.Y},
		ShowCmd:     int32(wp.ShowCmd),
		Flags:       wp.Flags,
	}, nil
}

func setPlacement(hwnd uintptr, p Placement) error {
	show := p.ShowCmd
	if show == 0 {
		show = ShowNormal
	}
	wp := windowPlacement{
		Length:         uint32(unsafe.Sizeof(windowPlacement{})),
		Flags:          p.Flags,
		ShowCmd:        uint32(show),
		MinPosition:    winPoint{X: p.MinPosition.X, Y: p.MinPosition.Y},
		MaxPosition:    winPoint{X: p.MaxPosition.X, Y: p.MaxPosition.Y},
		NormalPosition: rectToWin(p.NormalRect),
	}
	ret, _, err := procSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp)))
	if ret == 0 {
		return fmt.Errorf("设置窗口状态失败：%w", err)
	}
	return nil
}

func windowScreenRect(hwnd uintptr) (Rect, error) {
	var r winRect
	ret, _, err := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	if ret == 0 {
		return Rect{}, fmt.Errorf("读取窗口位置失败：%w", err)
	}
	return r.toRect(), nil
}

const (
	swpNoActivate    = 0x0010
	swpNoZOrder      = 0x0004
	swpNoOwnerZOrder = 0x0200
)

func setWindowRect(hwnd uintptr, r Rect) error {
	ret, _, err := procSetWindowPos.Call(hwnd, 0,
		uintptr(r.X), uintptr(r.Y), uintptr(r.Width), uintptr(r.Height),
		uintptr(swpNoActivate|swpNoZOrder|swpNoOwnerZOrder))
	if ret == 0 {
		return fmt.Errorf("调整窗口位置失败：%w", err)
	}
	return nil
}

// windowVisibleFrameInsets returns the invisible DWM shadow border insets
// (left, top, right, bottom) between GetWindowRect and DWMWA_EXTENDED_FRAME_BOUNDS.
// DwmGetWindowAttribute returns HRESULT S_OK (0) on success.
func windowVisibleFrameInsets(hwnd uintptr) (left, top, right, bottom int32) {
	if procDwmGetWindowAttribute.Find() != nil {
		return 0, 0, 0, 0
	}
	var wr, fr winRect
	ret, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
	if ret == 0 {
		return 0, 0, 0, 0
	}
	hr, _, _ := procDwmGetWindowAttribute.Call(
		hwnd,
		uintptr(dwmwaExtendedFrameBounds),
		uintptr(unsafe.Pointer(&fr)),
		unsafe.Sizeof(fr),
	)
	if hr != 0 {
		return 0, 0, 0, 0
	}
	l := fr.Left - wr.Left
	t := fr.Top - wr.Top
	r := wr.Right - fr.Right
	b := wr.Bottom - fr.Bottom
	if l < 0 || l >= 64 || t < 0 || t >= 64 || r < 0 || r >= 64 || b < 0 || b >= 64 {
		return 0, 0, 0, 0
	}
	return l, t, r, b
}

func setWindowVisibleRect(hwnd uintptr, r Rect) error {
	beforeDPI := windowMonitorDPI(hwnd)
	l, t, ri, b := windowVisibleFrameInsets(hwnd)
	adjusted := Rect{
		X:      r.X - l,
		Y:      r.Y - t,
		Width:  r.Width + l + ri,
		Height: r.Height + t + b,
	}
	if err := setWindowRect(hwnd, adjusted); err != nil {
		return err
	}
	if windowMonitorDPI(hwnd) != beforeDPI {
		l2, t2, ri2, b2 := windowVisibleFrameInsets(hwnd)
		if l2 != l || t2 != t || ri2 != ri || b2 != b {
			adjusted2 := Rect{
				X:      r.X - l2,
				Y:      r.Y - t2,
				Width:  r.Width + l2 + ri2,
				Height: r.Height + t2 + b2,
			}
			return setWindowRect(hwnd, adjusted2)
		}
	}
	return nil
}

func windowMonitorDPI(hwnd uintptr) uint32 {
	if hwnd == 0 || procMonitorFromWindow.Find() != nil {
		return defaultMonitorDPI
	}
	hMon, _, _ := procMonitorFromWindow.Call(hwnd, uintptr(monitorDefaultToNearest))
	if hMon == 0 {
		return defaultMonitorDPI
	}
	return monitorDPI(hMon)
}

func focusWindow(hwnd uintptr, pid int) {
	if hwnd == 0 {
		return
	}
	if pid > 0 && procAllowSetForegroundWindow.Find() == nil {
		_, _, _ = procAllowSetForegroundWindow.Call(uintptr(uint32(pid)))
	}
	if procSetForegroundWindow.Find() == nil {
		_, _, _ = procSetForegroundWindow.Call(hwnd)
	}
}

func windowOwnerPID(hwnd uintptr) int {
	if hwnd == 0 {
		return 0
	}
	var pid uint32
	_, _, _ = procGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return int(pid)
}

type monitorInfo struct {
	Size       uint32
	Monitor    winRect
	Work       winRect
	Flags      uint32
	DeviceName [32]uint16
}

const monitorInfoPrimary = 0x1

// Enumeration state is shared by the two package-level callbacks below.
// syscall.NewCallback slots are a fixed, unreleasable resource (the Go
// runtime only has a small table of them), so each callback must be
// created exactly once for the lifetime of the process and guarded by a
// mutex for the duration of one enumeration.
var (
	enumMu           sync.Mutex
	enumMonitors     []Monitor
	enumWindowPID    int
	enumWindowResult []WindowInfo
)

var enumMonitorsCallback = syscall.NewCallback(func(hMonitor uintptr, _ uintptr, _ uintptr, _ uintptr) uintptr {
	info := monitorInfo{Size: uint32(unsafe.Sizeof(monitorInfo{}))}
	ret, _, _ := procGetMonitorInfoW.Call(hMonitor, uintptr(unsafe.Pointer(&info)))
	if ret == 0 {
		return 1
	}
	enumMonitors = append(enumMonitors, Monitor{
		ID:        len(enumMonitors),
		Primary:   info.Flags&monitorInfoPrimary != 0,
		WorkArea:  info.Work.toRect(),
		DPI:       monitorDPI(hMonitor),
		DeviceKey: syscall.UTF16ToString(info.DeviceName[:]),
	})
	return 1
})

var enumProcessWindowsCallback = syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
	var owner uint32
	_, _, _ = procGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&owner)))
	if int(owner) != enumWindowPID {
		return 1
	}
	visible, _, _ := procIsWindowVisible.Call(hwnd)
	if visible == 0 {
		return 1
	}
	info := WindowInfo{HWND: hwnd}
	var classBuf [256]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&classBuf[0])), uintptr(len(classBuf)))
	if n > 0 {
		info.ClassName = syscall.UTF16ToString(classBuf[:n])
	}
	var titleBuf [512]uint16
	n, _, _ = procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&titleBuf[0])), uintptr(len(titleBuf)))
	if n > 0 {
		info.Title = syscall.UTF16ToString(titleBuf[:n])
	}
	if r, err := windowScreenRect(hwnd); err == nil {
		info.Area = int64(r.Width) * int64(r.Height)
	}
	if ownerHwnd, _, _ := procGetWindow.Call(hwnd, uintptr(gwOwner)); ownerHwnd != 0 {
		info.Owned = true
	}
	if exStyle, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlExStyle); exStyle&wsExToolWindow != 0 {
		info.ToolWindow = true
	}
	enumWindowResult = append(enumWindowResult, info)
	return 1
})

func listMonitors() ([]Monitor, error) {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumMonitors = enumMonitors[:0]
	ret, _, err := procEnumDisplayMonitors.Call(0, 0, enumMonitorsCallback, 0)
	if ret == 0 {
		return nil, fmt.Errorf("枚举显示器失败：%w", err)
	}
	out := make([]Monitor, len(enumMonitors))
	copy(out, enumMonitors)
	return out, nil
}

func listProcessWindows(pid int) ([]WindowInfo, error) {
	if pid <= 0 {
		return nil, fmt.Errorf("进程号无效")
	}
	enumMu.Lock()
	defer enumMu.Unlock()
	enumWindowPID = pid
	enumWindowResult = enumWindowResult[:0]
	ret, _, err := procEnumWindows.Call(enumProcessWindowsCallback, 0)
	if ret == 0 {
		return nil, fmt.Errorf("枚举窗口失败：%w", err)
	}
	out := make([]WindowInfo, len(enumWindowResult))
	copy(out, enumWindowResult)
	return out, nil
}
