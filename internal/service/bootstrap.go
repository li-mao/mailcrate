package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
)

// BootstrapCredential 是仅启动时使用的明文凭据。Bootstrap 返回后调用方
// 绝不能记录或保留这些值。
type BootstrapCredential struct {
	Username string
	Password string
}

// BootstrapConfig 包含恰好一个管理员与三个用户账号。
type BootstrapConfig struct {
	Admin BootstrapCredential
	Users []BootstrapCredential
}

// Bootstrap 幂等地创建缺失的已配置账号。已有行永不被更新，避免配置漂移
// 改变角色或密码。
func Bootstrap(ctx context.Context, users UserStore, configuration BootstrapConfig, timeSource clock.Clock) error {
	accounts, err := validateBootstrapConfig(configuration)
	if err != nil {
		return err
	}
	for _, account := range accounts {
		if _, err := users.GetUserByUsername(ctx, account.credential.Username); err == nil {
			continue
		} else if !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("find bootstrap user: %w", err)
		}
		passwordHash, err := domain.Hash(account.credential.Password)
		if err != nil {
			return fmt.Errorf("hash bootstrap password: %w", err)
		}
		id, err := domain.Generate(18)
		if err != nil {
			return fmt.Errorf("generate bootstrap user ID: %w", err)
		}
		_, _, err = users.CreateUserIfAbsent(ctx, domain.User{
			ID: id, Username: account.credential.Username, PasswordHash: passwordHash,
			Role: account.role, CreatedAt: timeSource.Now(),
		})
		if err != nil {
			return fmt.Errorf("create bootstrap user: %w", err)
		}
	}
	return nil
}

type bootstrapAccount struct {
	credential BootstrapCredential
	role       domain.Role
}

func validateBootstrapConfig(configuration BootstrapConfig) ([]bootstrapAccount, error) {
	if len(configuration.Users) != 3 {
		return nil, fmt.Errorf("bootstrap requires exactly one administrator and three users")
	}
	accounts := make([]bootstrapAccount, 0, 4)
	accounts = append(accounts, bootstrapAccount{credential: configuration.Admin, role: domain.RoleAdmin})
	for _, user := range configuration.Users {
		accounts = append(accounts, bootstrapAccount{credential: user, role: domain.RoleUser})
	}
	seen := make(map[string]struct{}, len(accounts))
	for index := range accounts {
		accounts[index].credential.Username = normalizeUsername(accounts[index].credential.Username)
		if accounts[index].credential.Username == "" || strings.TrimSpace(accounts[index].credential.Password) == "" {
			return nil, fmt.Errorf("bootstrap usernames and passwords are required")
		}
		if _, exists := seen[accounts[index].credential.Username]; exists {
			return nil, fmt.Errorf("bootstrap usernames must be unique")
		}
		seen[accounts[index].credential.Username] = struct{}{}
	}
	return accounts, nil
}
