package app

import (
	"context"
	"database/sql"
	"os"
	"strings"

	"github.com/redis/go-redis/v9"

	"github.com/TokenFlux/TokenRouter/internal/app/lifecycle"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	providerhttp "github.com/TokenFlux/TokenRouter/internal/provider/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation/traffic"
	providerpostgres "github.com/TokenFlux/TokenRouter/internal/provider/postgres"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	routingpostgres "github.com/TokenFlux/TokenRouter/internal/routing/postgres"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	schedulerredis "github.com/TokenFlux/TokenRouter/internal/scheduler/rediscache"
)

// provider_operations.go connects the shared provider job queue to its
// credential and traffic workers. Relogin keeps the selected provider ID
// throughout recovery. The worker checks access-token eviction directly
// before recovering a 401 so a Redis failure can resume on a later claim.

// provideProviderOperations registers both workers under the application
// lifecycle. A node without a Revive key can still report a legacy
// checkpoint for manual review without performing an external mutation.
// @project-doc docs/operations/provider_maintenance.md#provider_operations
func provideProviderOperations(db *sql.DB, redisClient *redis.Client, store *providerpostgres.ProviderStore, groups *routingpostgres.GroupStore, admin *provider.Admin, concurrency scheduler.ConcurrencyCache, quota *provider.QuotaSettingsCache, manager *lifecycle.Manager, tokens provider.AccessTokenCache) *providerhttp.OperationHandler {
	taskStore := providerpostgres.NewOperationStore(db)
	key := reviveAPIKey()
	if key == "" {
		taskStore = taskStore.WithoutRevive()
	}
	relogin := provider.NewReloginService(admin, provideradapter.NewReviveClient(key), tokens)
	push := traffic.New(store, groups, providerpostgres.NewTrafficStore(db), schedulerredis.NewStickyCache(redisClient), concurrency, func(record *provider.Record) *provider.ModelRulesSnapshot {
		return provider.PrepareModelRules(record, provideradapter.ModelDefaults(), provideradapter.ModelRules(record))
	}, quota.GetOpenAIQuotaAutoPauseSettings)
	worker := operation.NewWorker(taskStore, databaseAdvisoryLease(db), relogin.Run, push.Run)
	manager.Register(lifecycle.Hook{Name: "ProviderOperations", StartOrder: 160, StopOrder: 20, Start: worker.Start, Stop: worker.StopContext})
	service := operation.NewService(taskStore, relogin.Preview, push.Validate, func(ctx context.Context, id int64) (string, error) {
		record, err := store.GetByID(ctx, id)
		if err != nil {
			return "", err
		}
		return record.Name, nil
	})
	return providerhttp.NewOperationHandler(service)
}

// reviveAPIKey reads the server credential for manual and scheduled logins.
func reviveAPIKey() string {
	return strings.TrimSpace(os.Getenv("REVIVE_API_KEY"))
}
