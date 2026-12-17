package cli

import (
	"strings"
	"testing"
	"unsafe"
)

// The callbacks handed to WebView2 have four methods. COM asks every object
// whether it is also something else; a yes to an interface with more methods
// would have it call past the end of the table.
func TestHandlerAnswersOnlyForItself(t *testing.T) {
	h := newHandler(func(this, a, b uintptr) uintptr { return 0 })
	ask := func(iid [16]byte) (uintptr, uintptr) {
		var out uintptr
		hr := handlerQI(h.ptr(), uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&out)))
		return hr, out
	}
	unknown := [16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0xC0, 0, 0, 0, 0, 0, 0, 0x46}
	marshal := [16]byte{3, 0, 0, 0, 0, 0, 0, 0, 0xC0, 0, 0, 0, 0, 0, 0, 0x46}
	agile := [16]byte{0x94, 0x2B, 0xEA, 0x94, 0xCC, 0xE9, 0xE0, 0x49, 0xC0, 0xFF, 0xEE, 0x64, 0xCA, 0x8F, 0x5B, 0x90}
	own := [16]byte{0x4E, 0x8A, 0x33, 0x89, 0xC9, 0xD8, 0x4B, 0xD2, 0xB6, 0xB5, 0x12, 0x4F, 0xEE, 0x6C, 0xC1, 0x4D}
	for name, id := range map[string][16]byte{"IUnknown": unknown, "its own interface": own} {
		if hr, out := ask(id); hr != 0 || out != h.ptr() {
			t.Errorf("%s: hr=%#x out=%#x, want the object itself", name, hr, out)
		}
	}
	for name, id := range map[string][16]byte{"IMarshal": marshal, "IAgileObject": agile} {
		if hr, out := ask(id); hr != eNoInterface || out != 0 {
			t.Errorf("%s: hr=%#x out=%#x, want a refusal", name, hr, out)
		}
	}
}

// The page hears from the window only through these four words.
func TestWindowScriptSpeaksTheWindowsWords(t *testing.T) {
	for _, word := range []string{`"min"`, `"max"`, `"close"`, `say("drag")`, `"kite:"`} {
		if !strings.Contains(windowScript, word) {
			t.Errorf("window.js does not say %s", word)
		}
	}
}
