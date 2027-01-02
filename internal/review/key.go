// Package review é o painel onde uma pessoa aprova o que os agentes propõem. Nenhum token de agente entra aqui.
package review

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1" // exigido pelo TOTP que os aplicativos de celular implementam (RFC 6238)
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	MinPassword = 12
	iterations  = 600_000 // mínimo da OWASP para PBKDF2 com SHA-256
	totpStep    = 30
)

var base32Text = base32.StdEncoding.WithPadding(base32.NoPadding)

// Key é o conteúdo do segredo review_key. Fica fora do banco: ler o banco não basta para aprovar.
type Key struct {
	Salt       []byte `json:"salt"`
	Password   []byte `json:"password"`
	Iterations int    `json:"iterations"`
	TOTP       []byte `json:"totp"`

	mu       sync.Mutex
	lastStep uint64
}

// NewKey cria a chave e o endereço que o aplicativo de códigos do celular lê.
func NewKey(password, account string) (*Key, string, error) {
	if len([]rune(password)) < MinPassword {
		return nil, "", fmt.Errorf("a senha precisa ter %d caracteres ou mais", MinPassword)
	}
	k := &Key{Salt: make([]byte, 16), TOTP: make([]byte, 20), Iterations: iterations}
	_, _ = rand.Read(k.Salt) // desde o Go 1.24, nunca devolve erro
	_, _ = rand.Read(k.TOTP)
	var err error
	if k.Password, err = k.derive(password); err != nil {
		return nil, "", err
	}
	uri := url.URL{Scheme: "otpauth", Host: "totp", Path: "/ChronoMem:" + account,
		RawQuery: url.Values{"secret": {base32Text.EncodeToString(k.TOTP)}, "issuer": {"ChronoMem"}}.Encode()}
	return k, uri.String(), nil
}

func ParseKey(raw string) (*Key, error) {
	var k Key
	if err := json.Unmarshal([]byte(raw), &k); err != nil {
		return nil, errors.New("review_key inválida; crie outra com chronomem review-key")
	}
	if len(k.Salt) < 16 || len(k.Password) != sha256.Size || len(k.TOTP) < 16 || k.Iterations < iterations {
		return nil, errors.New("review_key incompleta; crie outra com chronomem review-key")
	}
	return &k, nil
}

func (k *Key) derive(password string) ([]byte, error) {
	sum, err := pbkdf2.Key(sha256.New, password, k.Salt, k.Iterations, sha256.Size)
	if err != nil {
		return nil, fmt.Errorf("derivar senha: %w", err)
	}
	return sum, nil
}

// Check confere senha e código sempre juntos, para o erro não dizer qual dos dois está certo. Cada código vale uma vez.
func (k *Key) Check(password, code string, now time.Time) (bool, error) {
	sum, err := k.derive(password)
	if err != nil {
		return false, err
	}
	rightPassword := subtle.ConstantTimeCompare(sum, k.Password) == 1
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	current := uint64(now.Unix()) / totpStep
	k.mu.Lock()
	defer k.mu.Unlock()
	matched := uint64(0)
	for step := current - 1; step <= current+1; step++ { // tolera um passo de diferença no relógio
		if step > k.lastStep && subtle.ConstantTimeCompare([]byte(k.code(step)), []byte(code)) == 1 {
			matched = step
		}
	}
	if !rightPassword || matched == 0 {
		return false, nil
	}
	k.lastStep = matched
	return true, nil
}

// sessionMAC é o que o banco guarda de cada sessão. Outra review_key gera outro valor, então trocar a chave encerra todas.
func (k *Key) sessionMAC(token string) []byte {
	mac := hmac.New(sha256.New, k.TOTP)
	_, _ = mac.Write([]byte("sessao:" + token)) // hash.Hash nunca devolve erro
	return mac.Sum(nil)
}

func (k *Key) code(step uint64) string {
	mac := hmac.New(sha1.New, k.TOTP)
	_, _ = mac.Write(binary.BigEndian.AppendUint64(nil, step)) // hash.Hash nunca devolve erro
	sum := mac.Sum(nil)
	at := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[at:at+4])&0x7fffffff)%1_000_000)
}

func (k *Key) sealer() (cipher.AEAD, error) {
	secret, err := hkdf.Key(sha256.New, k.TOTP, k.Salt, "chronomem: códigos de conexão", 32)
	if err != nil {
		return nil, fmt.Errorf("derivar chave dos códigos: %w", err)
	}
	block, err := aes.NewCipher(secret)
	if err != nil {
		return nil, fmt.Errorf("preparar cifra: %w", err)
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// seal cifra o código de uma conexão. O SHA-256 entra na conferência: um texto cifrado não serve em outra linha do banco.
func (k *Key) seal(token string, sum []byte) ([]byte, error) {
	aead, err := k.sealer()
	if err != nil {
		return nil, err
	}
	return aead.Seal(nil, nil, []byte(token), sum), nil
}

// unseal falha para todo código guardado antes de a review_key ser trocada.
func (k *Key) unseal(sealed, sum []byte) (string, error) {
	aead, err := k.sealer()
	if err != nil {
		return "", err
	}
	token, err := aead.Open(nil, nil, sealed, sum)
	if err != nil {
		return "", errSealed
	}
	return string(token), nil
}

var errSealed = errors.New("código guardado com outra chave do painel")
