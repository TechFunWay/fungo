// Package cryptfield 提供数据库字段的对称加密：敏感列（身份证号、银行卡号、
// Webhook 地址里的令牌等）落库前 Seal、读出后 Open，密文在库文件备份里不可读。
//
// 算法是 AES-256-GCM：key 为任意长度的口令串，内部 SHA-256 派生 32 字节密钥；
// 每次加密随机 12 字节 nonce，密文格式 `v1:<base64(nonce|ciphertext)>`。
// AAD 固定为域分隔串，防止密文在不同字段间挪用。
//
// 密钥来源由应用决定（推荐 sysconfig 存随机长串、internal 键不外泄）；
// 本包不管理密钥的生命周期。
package cryptfield

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	prefix   = "v1:"
	aadValue = "appforge:cryptfield:v1"
)

// Seal 加密明文。空串原样返回空串（让空列保持空，不做无意义的密文）。
func Seal(plaintext, key string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if key == "" {
		return "", errors.New("cryptfield: key 不能为空")
	}
	gcm, err := cipherFromKey(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("cryptfield: 生成 nonce 失败: %w", err)
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), []byte(aadValue))
	return prefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// Open 解密 Seal 的产物。空串原样返回；格式不对或认证失败一律报错，
// 绝不静默返回半截明文。
func Open(sealed, key string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	if key == "" {
		return "", errors.New("cryptfield: key 不能为空")
	}
	if !strings.HasPrefix(sealed, prefix) {
		return "", errors.New("cryptfield: 密文格式不对（缺少 v1: 前缀）")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, prefix))
	if err != nil {
		return "", fmt.Errorf("cryptfield: base64 解码失败: %w", err)
	}
	gcm, err := cipherFromKey(key)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("cryptfield: 密文过短")
	}
	nonce, ciphertext := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, []byte(aadValue))
	if err != nil {
		return "", fmt.Errorf("cryptfield: 解密失败（密钥不对或数据损坏）: %w", err)
	}
	return string(plain), nil
}

// IsSealed 判断文本是否已是本包的密文形态（字段迁移时避免二次加密）。
func IsSealed(s string) bool { return strings.HasPrefix(s, prefix) }

func cipherFromKey(key string) (cipher.AEAD, error) {
	sum := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, fmt.Errorf("cryptfield: 构建密码块失败: %w", err)
	}
	return cipher.NewGCM(block)
}
