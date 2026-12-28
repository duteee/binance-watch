package profiles

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
)

var (
	errMaster = errors.New("无法读取账户主密钥，请恢复原 BT_MASTER_KEY 或 profiles.key 并使用原服务用户")
	errUnlock = errors.New("账户凭据无法验证，请检查主密钥与数据库是否匹配")
)

// Use distinct derived keys for authenticated encryption and duplicate lookup.
// The encrypted blob includes a fresh nonce and is bound to one ID and mode.
type vault struct {
	cipher cipher.AEAD
	tagKey []byte
}

type sealed struct {
	blob, keyTag, secretTag []byte
}

func openVault(path string, create bool) (*vault, error) {
	return openPurposeVault(path, create, "binance-trader/profiles/v1")
}

func openPurposeVault(path string, create bool, purpose string) (*vault, error) {
	var master []byte
	var err error
	if value := os.Getenv("BT_MASTER_KEY"); value != "" {
		master, err = base64.StdEncoding.Strict().DecodeString(value)
		if err != nil || len(master) != 32 {
			clear(master)
			return nil, errors.New("BT_MASTER_KEY 必须是 32 字节随机密钥的标准 Base64 编码")
		}
	} else {
		master, err = localMaster(path, create)
		if err != nil || len(master) != 32 {
			clear(master)
			return nil, errMaster
		}
	}
	defer clear(master)
	keys, err := hkdf.Key(sha256.New, master, nil, purpose, 64)
	if err != nil {
		return nil, errMaster
	}
	defer clear(keys)
	block, err := aes.NewCipher(keys[:32])
	if err != nil {
		return nil, errMaster
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, errMaster
	}
	return &vault{cipher: aead, tagKey: bytes.Clone(keys[32:])}, nil
}

// ChannelCipher separates notification secrets from trading credentials even
// when an installation supplies a single external master key.
func ChannelCipher(root string, create bool) (cipher.AEAD, error) {
	v, err := openPurposeVault(filepath.Join(root, "notifications.key"), create, "binance-trader/notifications/v1")
	if err != nil {
		return nil, errors.New("无法读取消息渠道密钥，请检查原数据目录及运行用户")
	}
	return v.cipher, nil
}

// A new file is created only before the first encrypted account is inserted.
// Never replace an existing file, including an invalid or truncated one.
func localMaster(path string, create bool) ([]byte, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && create {
		master := make([]byte, 32)
		rand.Read(master)
		defer clear(master)
		raw, err := protect(master)
		if err != nil {
			return nil, err
		}
		defer clear(raw)
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return nil, err
		}
		if _, err = f.Write(raw); err == nil {
			err = f.Sync()
		}
		if err = errors.Join(err, f.Close()); err != nil {
			return nil, err
		}
		return bytes.Clone(master), nil
	}
	if err != nil || !fi.Mode().IsRegular() || !privateMode(fi.Mode()) || fi.Size() < 1 || fi.Size() > 16384 {
		return nil, errMaster
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !os.SameFile(fi, st) || !privateMode(st.Mode()) {
		return nil, errMaster
	}
	raw, err := io.ReadAll(io.LimitReader(f, 16385))
	defer clear(raw)
	if err != nil || int64(len(raw)) != fi.Size() {
		return nil, errMaster
	}
	return unprotect(raw)
}

func validPair(key, secret string) bool {
	for _, v := range []string{key, secret} {
		if len(v) == 0 || len(v) > 512 {
			return false
		}
		for i := range len(v) {
			if v[i] < '!' || v[i] > '~' {
				return false
			}
		}
	}
	return key != secret
}

func (v *vault) tag(value string) []byte {
	h := hmac.New(sha256.New, v.tagKey)
	h.Write([]byte(value))
	return h.Sum(nil)
}

func (v *vault) encode(id, mode, key, secret string) sealed {
	plain := make([]byte, 0, len(key)+len(secret)+1)
	plain = append(plain, key...)
	plain = append(plain, 0)
	plain = append(plain, secret...)
	defer clear(plain)
	return sealed{blob: v.cipher.Seal(nil, nil, plain, []byte(id+"|"+mode)), keyTag: v.tag(key), secretTag: v.tag(secret)}
}

func (v *vault) decode(id, mode string, def bool, s sealed) (string, string, error) {
	if def || mode == "paper" {
		if s.blob != nil || s.keyTag != nil || s.secretTag != nil {
			return "", "", errCorrupt
		}
		return "", "", nil
	}
	if v == nil || (mode != "demo" && mode != "live") || len(s.blob) < v.cipher.Overhead() {
		return "", "", errUnlock
	}
	plain, err := v.cipher.Open(nil, nil, s.blob, []byte(id+"|"+mode))
	if err != nil {
		return "", "", errUnlock
	}
	defer clear(plain)
	a, b, ok := bytes.Cut(plain, []byte{0})
	key, secret := string(a), string(b)
	if !ok || !validPair(key, secret) || !hmac.Equal(v.tag(key), s.keyTag) || !hmac.Equal(v.tag(secret), s.secretTag) {
		return "", "", errUnlock
	}
	return key, secret, nil
}
