package store

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"strings"
)

type User struct {
	ID   int64  `json:"id,string"`
	Name string `json:"name"`
	Role string `json:"role"`
}

var ErrLogin = errors.New("账号或密码不正确")
var ErrThrottled = errors.New("登录尝试过多，请在十分钟后再试")
var ErrInput = errors.New("请检查输入的内容")

func validName(n string) bool { return n != "" && len(n) <= 120 && n == strings.TrimSpace(n) }
func passwordKey(p string, salt []byte) ([]byte, error) {
	return pbkdf2.Key(sha256.New, p, salt, 600000, 32)
}
func (s *Store) CreateUser(ctx context.Context, name, role, password string) error {
	if !validName(name) || (role != "maintainer" && role != "reader") || len(password) < 12 || len(password) > 1024 {
		return ErrInput
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	key, err := passwordKey(password, salt)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO users(id,name,role,salt,password_key) VALUES($1,$2,$3,$4,$5)`, s.IDs.Generate().Int64(), name, role, salt, key)
	return err
}
func (s *Store) Login(ctx context.Context, name, password string) (string, User, error) {
	var u User
	if !validName(name) || len(password) > 1024 {
		return "", u, ErrLogin
	}
	var n int
	err := s.DB.QueryRowContext(ctx, `INSERT INTO login_attempts(name,count) VALUES($1,1) ON CONFLICT(name) DO UPDATE SET
 count=CASE WHEN login_attempts.started < now()-interval '10 minutes' THEN 1 ELSE login_attempts.count+1 END,
 started=CASE WHEN login_attempts.started < now()-interval '10 minutes' THEN now() ELSE login_attempts.started END RETURNING count`, name).Scan(&n)
	if err != nil {
		return "", u, err
	}
	if n > 10 {
		return "", u, ErrThrottled
	}
	var salt, key []byte
	err = s.DB.QueryRowContext(ctx, "SELECT id,name,role,salt,password_key FROM users WHERE name=$1", name).Scan(&u.ID, &u.Name, &u.Role, &salt, &key)
	if errors.Is(err, sql.ErrNoRows) {
		salt = make([]byte, 16)
		key = make([]byte, 32)
	} else if err != nil {
		return "", u, err
	}
	got, err := passwordKey(password, salt)
	if err != nil {
		return "", u, err
	}
	if subtle.ConstantTimeCompare(got, key) != 1 || u.ID == 0 {
		return "", User{}, ErrLogin
	}
	token := rand.Text() + rand.Text()
	hashed := sha256.Sum256([]byte(token))
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", u, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM login_attempts WHERE name=$1 OR started<now()-interval '1 day'", name); err != nil {
		return "", u, err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at<=now()"); err != nil {
		return "", u, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO sessions VALUES($1,$2,now()+interval '14 days')", hashed[:], u.ID); err != nil {
		return "", u, err
	}
	return token, u, tx.Commit()
}
func (s *Store) CurrentUser(ctx context.Context, token string) (User, error) {
	var u User
	if token == "" {
		return u, sql.ErrNoRows
	}
	h := sha256.Sum256([]byte(token))
	err := s.DB.QueryRowContext(ctx, "SELECT u.id,u.name,u.role FROM users u JOIN sessions t ON t.user_id=u.id WHERE t.token_hash=$1 AND expires_at>now()", h[:]).Scan(&u.ID, &u.Name, &u.Role)
	return u, err
}
func (s *Store) Logout(ctx context.Context, token string) error {
	h := sha256.Sum256([]byte(token))
	_, err := s.DB.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash=$1", h[:])
	return err
}
