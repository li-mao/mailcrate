// Package imapserver 把邮箱仓库适配到 go-imap/v2 的服务器 API。
package imapserver

import (
	"crypto/tls"

	"github.com/emersion/go-imap/v2"
	goimapserver "github.com/emersion/go-imap/v2/imapserver"
	"github.com/limao/mailcrate/internal/mail"
)

// Server 包装 go-imap/v2 的服务器，并暴露隐式 TLS 包装所需的配置。
type Server struct {
	*goimapserver.Server
	TLSConfig *tls.Config
}

// NewServer 构造 IMAP 服务器。tlsConfig 为 nil 时允许明文认证（仅本地
// 开发）；非 nil 时提供给 STARTTLS，并由调用方负责隐式 TLS 监听。
func NewServer(service *mail.Service, repository Repository, tlsConfig *tls.Config) *Server {
	return &Server{
		Server: goimapserver.New(&goimapserver.Options{
			Caps: imap.CapSet{
				imap.CapIMAP4rev1: {},
				imap.CapUIDPlus:   {},
				imap.CapMove:      {},
			},
			InsecureAuth: tlsConfig == nil,
			TLSConfig:    tlsConfig,
			NewSession: func(_ *goimapserver.Conn) (goimapserver.Session, *goimapserver.GreetingData, error) {
				return newSession(service, repository), nil, nil
			},
		}),
		TLSConfig: tlsConfig,
	}
}
