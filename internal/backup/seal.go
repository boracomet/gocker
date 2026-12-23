package backup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"

	"github.com/boracomet/gocker/internal/core"
)

// A backup that leaves this machine is encrypted here, with a passphrase that the storage never sees.
//
//	64 bytes  head: magic, salt of the passphrase, number of the file
//	then      pieces of 64 KiB, each sealed with ChaCha20-Poly1305; the last one is marked, so a file that was cut
//	          off is noticed, and every piece has a number, so none can change places
const (
	sealMagic  = "gocker-enc-1\n"
	sealSuffix = ".enc"

	sealHead  = 64
	sealPiece = 64 << 10
	sealTag   = chacha20poly1305.Overhead

	minPassphrase = 12
)

var (
	errWrongPassphrase = core.Bad("passphrase", "wrong_passphrase", core.T(
		"The passphrase does not fit this backup, or the file is damaged. The passphrase is the one that was set when the storage was connected.",
		"Parola bu yedeğe uymuyor ya da dosya bozulmuş. Depolama bağlanırken belirlenen parola gerekir."))
	errPassphraseNeeded = core.Bad("passphrase", "backup_encrypted", core.T(
		"This backup is encrypted. Set GOCKER_BACKUP_PASSPHRASE to its passphrase and run this again.",
		"Bu yedek şifreli. GOCKER_BACKUP_PASSPHRASE değişkenine parolasını yazıp komutu yeniden çalıştırın."))
)

// master is made from the passphrase. That is slow on purpose, so it is done once and kept.
func master(passphrase string, salt []byte) []byte {
	return argon2.IDKey([]byte(passphrase), salt, 3, 64<<10, 2, 32)
}

func pieceCipher(master, head []byte) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, master, head[32:48], "gocker backup", chacha20poly1305.KeySize)
	if err != nil {
		return nil, err
	}
	return chacha20poly1305.New(key)
}

func pieceNonce(no int64, last bool) []byte {
	n := make([]byte, chacha20poly1305.NonceSize)
	binary.BigEndian.PutUint64(n[3:], uint64(no))
	if last {
		n[11] = 1
	}
	return n
}

// sealed is the encrypted form of a file. It is computed while it is read, from any place, so a piece of an upload can
// be sent again without a second file on the disk.
type sealed struct {
	src  io.ReaderAt
	n    int64 // of the plain file
	head []byte
	aead cipher.AEAD
}

func newSealed(src io.ReaderAt, size int64, master, salt []byte) (*sealed, error) {
	head := make([]byte, sealHead)
	copy(head, sealMagic)
	copy(head[16:32], salt)
	_, _ = rand.Read(head[32:48])
	a, err := pieceCipher(master, head)
	return &sealed{src: src, n: size, head: head, aead: a}, err
}

func (s *sealed) pieces() int64 { return max((s.n+sealPiece-1)/sealPiece, 1) }

func (s *sealed) size() int64 { return sealHead + s.n + s.pieces()*sealTag }

func (s *sealed) section(off, n int64) io.Reader {
	return io.NewSectionReader(&sealedView{s: s, no: -1}, off, n)
}

// sealedView remembers the piece it made last, because it is usually read in small steps.
type sealedView struct {
	s     *sealed
	no    int64
	piece []byte
}

func (v *sealedView) ReadAt(p []byte, off int64) (n int, err error) {
	for n < len(p) {
		if off >= v.s.size() {
			return n, io.EOF
		}
		from := v.s.head[min(off, sealHead):]
		if off >= sealHead {
			no := (off - sealHead) / (sealPiece + sealTag)
			if err := v.load(no); err != nil {
				return n, err
			}
			from = v.piece[(off-sealHead)%(sealPiece+sealTag):]
		}
		c := copy(p[n:], from)
		n, off = n+c, off+int64(c)
	}
	return n, nil
}

func (v *sealedView) load(no int64) error {
	if v.no == no {
		return nil
	}
	plain := make([]byte, min(sealPiece, v.s.n-no*sealPiece), sealPiece+sealTag)
	if _, err := v.s.src.ReadAt(plain, no*sealPiece); err != nil && (err != io.EOF || len(plain) > 0 && no != v.s.pieces()-1) {
		return fmt.Errorf("the file changed while it was sent: %w", err)
	}
	v.piece = v.s.aead.Seal(plain[:0], pieceNonce(no, no == v.s.pieces()-1), plain, v.s.head)
	v.no = no
	return nil
}

// isSealed looks at the first bytes of a file.
func isSealed(r io.ReaderAt) bool {
	b := make([]byte, len(sealMagic))
	_, err := r.ReadAt(b, 0)
	return err == nil && string(b) == sealMagic
}

// unseal gives back the plain file. An error other than io.EOF means that nothing of it can be trusted.
func unseal(r io.Reader, key func(salt []byte) []byte) (io.Reader, error) {
	in := bufio.NewReaderSize(r, 2*(sealPiece+sealTag))
	head := make([]byte, sealHead)
	if _, err := io.ReadFull(in, head); err != nil || !bytes.HasPrefix(head, []byte(sealMagic)) {
		return nil, errDamaged.With(errors.Join(err, errors.New("not an encrypted backup")))
	}
	a, err := pieceCipher(key(head[16:32]), head)
	if err != nil {
		return nil, err
	}
	return &unsealer{in: in, aead: a, head: head}, nil
}

type unsealer struct {
	in   *bufio.Reader
	aead cipher.AEAD
	head []byte
	no   int64
	buf  [sealPiece + sealTag]byte
	left []byte
	end  bool
}

func (u *unsealer) Read(p []byte) (int, error) {
	for len(u.left) == 0 {
		if u.end {
			return 0, io.EOF
		}
		n, err := io.ReadFull(u.in, u.buf[:])
		if err != nil && err != io.ErrUnexpectedEOF {
			return 0, errDamaged.With(fmt.Errorf("the file ends too early: %w", err))
		}
		_, more := u.in.Peek(1)
		if more != nil && more != io.EOF {
			return 0, more
		}
		u.end = more == io.EOF
		if u.left, err = u.aead.Open(u.buf[:0], pieceNonce(u.no, u.end), u.buf[:n], u.head); err != nil {
			if u.no == 0 {
				return 0, errWrongPassphrase
			}
			return 0, errDamaged.With(err)
		}
		u.no++
	}
	n := copy(p, u.left)
	u.left = u.left[n:]
	return n, nil
}

// Unlock returns the name of a readable backup file. One from a storage is encrypted; then a plain copy is made in
// dataDir, which done deletes.
func Unlock(ctx context.Context, name, passphrase, dataDir string) (plain string, done func(), err error) {
	done = func() {}
	f, err := os.Open(name)
	if err != nil {
		return "", done, err
	}
	defer f.Close()
	if !isSealed(f) {
		return name, done, nil
	}
	if passphrase == "" {
		return "", done, errPassphraseNeeded
	}
	r, err := unseal(ctxReader{ctx, f}, func(salt []byte) []byte { return master(passphrase, salt) })
	if err != nil {
		return "", done, err
	}
	tmp, err := os.MkdirTemp(dataDir, ".unlocked-")
	if err != nil {
		return "", done, err
	}
	done = func() { _ = os.RemoveAll(tmp) }
	plain = filepath.Join(tmp, "backup.tar.gz")
	if err := createFile(plain, func(w io.Writer) error { _, err := io.Copy(w, r); return err }); err != nil {
		done()
		return "", func() {}, err
	}
	return plain, done, nil
}
