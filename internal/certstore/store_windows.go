//go:build windows

package certstore

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/asn1"
	"fmt"
	"io"
	"math/big"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	crypt32                            = syscall.NewLazyDLL("crypt32.dll")
	procCryptAcquireCertificatePrivKey = crypt32.NewProc("CryptAcquireCertificatePrivateKey")
	procCertDuplicateContext           = crypt32.NewProc("CertDuplicateCertificateContext")
	procCertGetContextProperty         = crypt32.NewProc("CertGetCertificateContextProperty")
	procNCryptOpenStorageProvider      = ncrypt.NewProc("NCryptOpenStorageProvider")
	procNCryptOpenKey                  = ncrypt.NewProc("NCryptOpenKey")
	ncrypt                             = syscall.NewLazyDLL("ncrypt.dll")
	procNCryptSignHash                 = ncrypt.NewProc("NCryptSignHash")
	procNCryptFreeObject               = ncrypt.NewProc("NCryptFreeObject")
)

const (
	certStoreProvSystemW        = 10
	certSystemStoreCurrentUser  = 1 << 16
	certSystemStoreLocalMachine = 2 << 16
	certStoreReadOnly           = 0x00008000
	certStoreOpenExisting       = 0x00004000

	cryptAcquireSilent        = 0x00000040
	cryptAcquireOnlyNCryptKey = 0x00040000
	certNCryptKeySpec         = 0xFFFFFFFF

	ncryptSilent   = 0x00000040
	bcryptPadPKCS1 = 0x00000002
	bcryptPadPSS   = 0x00000008
)

type storeRef struct {
	location uint32
	name     string
	label    string
}

// Where certificate clients put server certificates: win-acme uses WebHosting or My, Certify The Web My.
var certStores = []storeRef{
	{certSystemStoreLocalMachine, "WebHosting", `LocalMachine\WebHosting`},
	{certSystemStoreLocalMachine, "My", `LocalMachine\My`},
	{certSystemStoreCurrentUser, "My", `CurrentUser\My`},
}

func openStore(location uint32, name string) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	return syscall.CertOpenStore(certStoreProvSystemW, 0, 0,
		location|certStoreReadOnly|certStoreOpenExisting, uintptr(unsafe.Pointer(p)))
}

// osPtr turns an address Windows returned (memory it owns, outside the Go heap) into a pointer.
func osPtr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

func certBytes(ctx *syscall.CertContext) []byte {
	return append([]byte{}, unsafe.Slice(ctx.EncodedCert, ctx.Length)...)
}

type candidate struct {
	leaf  *x509.Certificate
	ctx   *syscall.CertContext // duplicated: freed by the caller
	store string
}

func load(host string) (*tls.Certificate, Info, error) {
	now := time.Now()
	var cands []candidate
	var notes []string
	for _, s := range certStores {
		h, err := openStore(s.location, s.name)
		if err != nil {
			continue
		}
		var ctx *syscall.CertContext
		for {
			ctx, err = syscall.CertEnumCertificatesInStore(h, ctx)
			if err != nil || ctx == nil {
				break
			}
			c, err := x509.ParseCertificate(certBytes(ctx))
			if err != nil || !IsLetsEncrypt(c) {
				continue
			}
			if why := unusableReason(c, host, now); why != "" {
				notes = append(notes, fmt.Sprintf("%s in %s: %s", c.Subject.CommonName, s.label, why))
				continue
			}
			r, _, _ := procCertDuplicateContext.Call(uintptr(unsafe.Pointer(ctx)))
			if r == 0 {
				continue
			}
			dup := (*syscall.CertContext)(osPtr(r))
			cands = append(cands, candidate{leaf: c, ctx: dup, store: s.label})
		}
		syscall.CertCloseStore(h, 0)
	}
	defer func() {
		for _, c := range cands {
			if c.ctx != nil {
				syscall.CertFreeCertificateContext(c.ctx)
			}
		}
	}()
	if len(cands) == 0 {
		if len(notes) > 0 {
			return nil, Info{}, fmt.Errorf("%w (%s)", ErrNone, strings.Join(notes, "; "))
		}
		return nil, Info{}, fmt.Errorf("%w in LocalMachine\\WebHosting, LocalMachine\\My or CurrentUser\\My", ErrNone)
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].leaf.NotBefore.After(cands[j].leaf.NotBefore) })
	var errs []string
	for i := range cands {
		c := &cands[i]
		signer, err := newSigner(c.ctx, c.leaf.PublicKey)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s in %s: %v", c.leaf.Subject.CommonName, c.store, err))
			continue
		}
		c.ctx = nil // the signer owns it now
		chain := [][]byte{c.leaf.Raw}
		for _, ic := range intermediates(c.leaf) {
			chain = append(chain, ic.Raw)
		}
		cert := &tls.Certificate{Certificate: chain, PrivateKey: signer, Leaf: c.leaf}
		return cert, describe(c.leaf, "Windows certificate store, "+c.store), nil
	}
	return nil, Info{}, fmt.Errorf("found Let's Encrypt certificates but couldn't use their private keys: %s",
		strings.Join(append(errs, notes...), "; "))
}

// intermediates walks up from leaf through the CA and My stores, stopping before the self-signed root.
func intermediates(leaf *x509.Certificate) []*x509.Certificate {
	var pool []*x509.Certificate
	for _, s := range []storeRef{{certSystemStoreLocalMachine, "CA", ""}, {certSystemStoreCurrentUser, "CA", ""},
		{certSystemStoreLocalMachine, "WebHosting", ""}, {certSystemStoreLocalMachine, "My", ""}} {
		h, err := openStore(s.location, s.name)
		if err != nil {
			continue
		}
		var ctx *syscall.CertContext
		for {
			ctx, err = syscall.CertEnumCertificatesInStore(h, ctx)
			if err != nil || ctx == nil {
				break
			}
			if c, err := x509.ParseCertificate(certBytes(ctx)); err == nil && c.IsCA {
				pool = append(pool, c)
			}
		}
		syscall.CertCloseStore(h, 0)
	}
	var out []*x509.Certificate
	cur := leaf
	for depth := 0; depth < 4; depth++ {
		var next *x509.Certificate
		for _, c := range pool {
			if string(c.RawSubject) == string(cur.RawIssuer) && cur.CheckSignatureFrom(c) == nil {
				if next == nil || c.NotAfter.After(next.NotAfter) {
					next = c
				}
			}
		}
		if next == nil || string(next.RawSubject) == string(next.RawIssuer) {
			break // not found, or the root: clients have their own
		}
		out = append(out, next)
		cur = next
	}
	return out
}

// signer signs with a CNG key held by Windows.
type signer struct {
	mu  sync.Mutex
	key uintptr
	ctx *syscall.CertContext
	pub crypto.PublicKey
}

func newSigner(ctx *syscall.CertContext, pub crypto.PublicKey) (*signer, error) {
	switch pub.(type) {
	case *rsa.PublicKey, *ecdsa.PublicKey:
	default:
		return nil, fmt.Errorf("unsupported key type %T", pub)
	}
	var key uintptr
	var spec uint32
	var mustFree int32
	r, _, e := procCryptAcquireCertificatePrivKey.Call(uintptr(unsafe.Pointer(ctx)),
		cryptAcquireSilent|cryptAcquireOnlyNCryptKey, 0, uintptr(unsafe.Pointer(&key)),
		uintptr(unsafe.Pointer(&spec)), uintptr(unsafe.Pointer(&mustFree)))
	if r == 0 || spec != certNCryptKeySpec {
		// A key kept by a legacy CryptoAPI provider (as win-acme and IIS often store RSA keys): CNG's software
		// key storage provider opens those containers too.
		k, err := openLegacyKey(ctx)
		if err != nil {
			if r == 0 {
				return nil, fmt.Errorf("private key: %s; %v", errText(e), err)
			}
			return nil, err
		}
		key, mustFree = k, 1
	}
	s := &signer{key: key, ctx: ctx, pub: pub} // the key handle is freed with the signer when mustFree says so
	runtime.SetFinalizer(s, func(s *signer) {
		if mustFree != 0 {
			procNCryptFreeObject.Call(s.key)
		}
		syscall.CertFreeCertificateContext(s.ctx)
	})
	return s, nil
}

func (s *signer) Public() crypto.PublicKey { return s.pub }

// cryptKeyProvInfo is CRYPT_KEY_PROV_INFO.
type cryptKeyProvInfo struct {
	ContainerName *uint16
	ProvName      *uint16
	ProvType      uint32
	Flags         uint32
	ProvParams    uint32
	ProvParam     uintptr
	KeySpec       uint32
}

const (
	certKeyProvInfoPropID = 2
	cryptMachineKeyset    = 0x20
	ncryptMachineKeyFlag  = 0x20
)

// openLegacyKey opens the certificate's CryptoAPI key container through the Microsoft Software Key Storage
// Provider (CNG key interop), so it can sign with PSS as TLS 1.3 needs.
func openLegacyKey(ctx *syscall.CertContext) (uintptr, error) {
	var size uint32
	if r, _, e := procCertGetContextProperty.Call(uintptr(unsafe.Pointer(ctx)), certKeyProvInfoPropID, 0,
		uintptr(unsafe.Pointer(&size))); r == 0 {
		return 0, fmt.Errorf("the certificate has no private key on this PC (%s)", errText(e))
	}
	buf := make([]uint64, (size+7)/8) // aligned for the pointers inside
	if r, _, e := procCertGetContextProperty.Call(uintptr(unsafe.Pointer(ctx)), certKeyProvInfoPropID,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size))); r == 0 {
		return 0, fmt.Errorf("reading the key's location: %s", errText(e))
	}
	info := (*cryptKeyProvInfo)(unsafe.Pointer(&buf[0]))
	ksp, _ := syscall.UTF16PtrFromString("Microsoft Software Key Storage Provider")
	var prov uintptr
	if r, _, _ := procNCryptOpenStorageProvider.Call(uintptr(unsafe.Pointer(&prov)), uintptr(unsafe.Pointer(ksp)), 0); r != 0 {
		return 0, fmt.Errorf("opening the key storage provider: %s", hresultText(r))
	}
	defer procNCryptFreeObject.Call(prov)
	flags := uintptr(ncryptSilent)
	if info.Flags&cryptMachineKeyset != 0 {
		flags |= ncryptMachineKeyFlag
	}
	var key uintptr
	r, _, _ := procNCryptOpenKey.Call(prov, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(info.ContainerName)),
		uintptr(info.KeySpec), flags)
	runtime.KeepAlive(buf)
	if r != 0 {
		return 0, fmt.Errorf("opening the private key: %s", hresultText(r))
	}
	return key, nil
}

func errText(e error) string {
	if en, ok := e.(syscall.Errno); ok {
		return hresultText(uintptr(en))
	}
	return fmt.Sprint(e)
}

// hresultText names the errors seen here, with what to do.
func hresultText(r uintptr) string {
	switch uint32(r) {
	case 0x80070005, 5, 0x80090010:
		return "access denied: this account can't read the key (run at boot as SYSTEM, or grant access in certlm.msc > Manage Private Keys)"
	case 0x80090016:
		return "key not found"
	case 0x8009200B:
		return "no private key with the certificate"
	case 0x80090014, 0x80090009:
		return "unsupported key provider"
	}
	return fmt.Sprintf("error 0x%08X", uint32(r))
}

func hashName(h crypto.Hash) (string, error) {
	switch h {
	case crypto.SHA256:
		return "SHA256", nil
	case crypto.SHA384:
		return "SHA384", nil
	case crypto.SHA512:
		return "SHA512", nil
	case crypto.SHA1:
		return "SHA1", nil
	}
	return "", fmt.Errorf("unsupported hash %v", h)
}

type pkcs1Padding struct{ alg *uint16 }

type pssPadding struct {
	alg  *uint16
	salt uint32
}

func (s *signer) sign(padding unsafe.Pointer, digest []byte, flags uint32) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var size uint32
	r, _, _ := procNCryptSignHash.Call(s.key, uintptr(padding), uintptr(unsafe.Pointer(&digest[0])),
		uintptr(len(digest)), 0, 0, uintptr(unsafe.Pointer(&size)), uintptr(flags|ncryptSilent))
	if r != 0 {
		return nil, fmt.Errorf("NCryptSignHash: 0x%08X", uint32(r))
	}
	sig := make([]byte, size)
	r, _, _ = procNCryptSignHash.Call(s.key, uintptr(padding), uintptr(unsafe.Pointer(&digest[0])),
		uintptr(len(digest)), uintptr(unsafe.Pointer(&sig[0])), uintptr(size), uintptr(unsafe.Pointer(&size)),
		uintptr(flags|ncryptSilent))
	runtime.KeepAlive(padding)
	if r != 0 {
		return nil, fmt.Errorf("NCryptSignHash: 0x%08X", uint32(r))
	}
	return sig[:size], nil
}

func (s *signer) Sign(_ io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	switch s.pub.(type) {
	case *ecdsa.PublicKey:
		raw, err := s.sign(nil, digest, 0)
		if err != nil {
			return nil, err
		}
		// CNG gives r || s; TLS wants ASN.1
		half := len(raw) / 2
		return asn1.Marshal(struct{ R, S *big.Int }{new(big.Int).SetBytes(raw[:half]), new(big.Int).SetBytes(raw[half:])})
	case *rsa.PublicKey:
		name, err := hashName(opts.HashFunc())
		if err != nil {
			return nil, err
		}
		alg, _ := syscall.UTF16PtrFromString(name)
		if pss, ok := opts.(*rsa.PSSOptions); ok {
			salt := pss.SaltLength
			if salt == rsa.PSSSaltLengthEqualsHash || salt == rsa.PSSSaltLengthAuto {
				salt = opts.HashFunc().Size()
			}
			p := &pssPadding{alg: alg, salt: uint32(salt)}
			sig, err := s.sign(unsafe.Pointer(p), digest, bcryptPadPSS)
			runtime.KeepAlive(p)
			return sig, err
		}
		p := &pkcs1Padding{alg: alg}
		sig, err := s.sign(unsafe.Pointer(p), digest, bcryptPadPKCS1)
		runtime.KeepAlive(p)
		return sig, err
	}
	return nil, fmt.Errorf("unsupported key")
}
