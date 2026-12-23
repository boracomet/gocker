package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/secret"
)

// One sealed word in the settings tells whether a key belongs to this database. Without it a wrong key would only
// show much later, after new values were sealed with it.
const (
	keyWordSetting = "secret.check"
	keyWord        = "gocker"
)

// ErrWrongKey means that the values in the database were sealed with another key.
var ErrWrongKey = &core.Error{Status: 500, Code: "wrong_key", Message: core.T(
	"The encryption key does not fit this database, so Gocker could not read the saved passwords and tokens. Put back the secret.key that belongs to it. If Gocker was set up with GOCKER_SECRET, set the same passphrase again; if it was not, remove GOCKER_SECRET.",
	"Şifreleme anahtarı bu veritabanına uymuyor, bu yüzden Gocker kayıtlı parolaları ve erişim anahtarlarını okuyamaz. Veritabanına ait secret.key dosyasını geri koyun. Gocker GOCKER_SECRET ile kurulduysa aynı parolayı yeniden ayarlayın; kurulmadıysa GOCKER_SECRET değişkenini kaldırın.")}

var errNoKeyWord = errors.New("the database holds no word to check the key with")

// CheckKey answers ErrWrongKey when box is not the key of this database.
func (s *Store) CheckKey(ctx context.Context, box *secret.Box) error {
	var sealed string
	ok, err := s.Setting(ctx, keyWordSetting, &sealed)
	if err != nil {
		return err
	}
	if !ok {
		return errNoKeyWord
	}
	word, err := box.Open("setting:"+keyWordSetting, sealed)
	if err != nil {
		return ErrWrongKey.With(err)
	}
	if word != keyWord {
		return ErrWrongKey
	}
	return nil
}

// ensureKey refuses a wrong key. A database without the word is new or older than this check: it gets the word
// when the key opens something in it, or when nothing is sealed yet.
func (s *Store) ensureKey(ctx context.Context) error {
	if err := s.CheckKey(ctx, s.Box); !errors.Is(err, errNoKeyWord) {
		return err
	}
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		if err := s.tryKey(ctx, tx, s.Box); err != nil {
			return err
		}
		word, err := json.Marshal(s.Box.Seal("setting:"+keyWordSetting, keyWord))
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO NOTHING`, keyWordSetting, string(word))
		return err
	})
	if err != nil {
		return err
	}
	return s.CheckKey(ctx, s.Box) // another process may have written the word first
}

// sealedValues lists every sealed value with its scope, as the modules named them when the check word came.
// Later ones need no entry: their database has the word.
const sealedValues = `
SELECT 'app_env:' || app_id || ':' || key, value_enc FROM app_env WHERE value_enc != ''
UNION ALL SELECT 'users:' || id || ':totp_enc', totp_enc FROM users WHERE totp_enc != ''
UNION ALL SELECT 'git_accounts:' || id || ':token', token_enc FROM git_accounts WHERE token_enc != ''
UNION ALL SELECT 'repos:' || id || ':webhook_secret', webhook_secret_enc FROM repos WHERE webhook_secret_enc != ''
UNION ALL SELECT 'channels:' || id || ':config_enc', config_enc FROM channels WHERE config_enc != ''
UNION ALL SELECT 'outbox:' || id || ':body_enc', body_enc FROM outbox WHERE body_enc != ''
UNION ALL SELECT 'tunnel_peers:' || id || ':preshared_enc', preshared_enc FROM tunnel_peers WHERE preshared_enc != ''
UNION ALL SELECT 'setting:' || key, value ->> '$' FROM settings WHERE value LIKE '"v1:%'
UNION ALL SELECT 'settings:mail.settings:passwordEnc', value ->> '$.passwordEnc' FROM settings WHERE key = 'mail.settings' AND value ->> '$.passwordEnc' != ''`

// tryKey answers ErrWrongKey when there are sealed values and box opens none of them.
func (s *Store) tryKey(ctx context.Context, tx *sql.Tx, box *secret.Box) error {
	if s.pg { // had the word from its first day
		return nil
	}
	rows, err := tx.QueryContext(ctx, sealedValues)
	if err != nil {
		return err
	}
	defer rows.Close()
	var failed error
	for rows.Next() {
		var scope, sealed string
		if err := rows.Scan(&scope, &sealed); err != nil {
			return err
		}
		_, err := box.Open(scope, sealed)
		if err == nil {
			return nil
		}
		failed = ErrWrongKey.With(err)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return failed
}
