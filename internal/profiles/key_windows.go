package profiles

import (
	"bytes"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// DPAPI binds the stored master key to the current Windows user. A service
// running without a user profile can instead supply BT_MASTER_KEY.
func protect(master []byte) ([]byte, error) {
	in := windows.DataBlob{Size: uint32(len(master)), Data: &master[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return copyAndFree(out), nil
}

func unprotect(raw []byte) ([]byte, error) {
	in := windows.DataBlob{Size: uint32(len(raw)), Data: &raw[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return copyAndFree(out), nil
}

func copyAndFree(out windows.DataBlob) []byte {
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	data := unsafe.Slice(out.Data, int(out.Size))
	defer clear(data)
	return bytes.Clone(data)
}

// os.FileMode permissions do not represent Windows ACLs.
func privateMode(os.FileMode) bool { return true }
