package winmgr

import "testing"

func TestPickMainWindowSkipsZeroAreaAndChineseDevTools(t *testing.T) {
	wins := []WindowInfo{
		{HWND: 1, Title: "Hidden Zero Area", Area: 0},
		{HWND: 2, Title: "开发者工具 - https://example.com", Area: 800 * 600},
		{HWND: 3, Title: "DevTools - https://example.com", Area: 900 * 700},
		{HWND: 4, Title: "Example - Google Chrome", Area: 640 * 480},
	}
	picked, err := PickMainWindow(wins)
	if err != nil {
		t.Fatalf("expected PickMainWindow to pick a window, got err: %v", err)
	}
	if picked != 4 {
		t.Fatalf("expected HWND 4, got %d", picked)
	}
}
