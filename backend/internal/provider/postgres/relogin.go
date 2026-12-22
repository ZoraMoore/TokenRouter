package postgres

import (
	"context"
	"slices"

	entsql "entgo.io/ent/dialect/sql"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	dbprovider "github.com/TokenFlux/TokenRouter/ent/provider"
	dbprovidergroup "github.com/TokenFlux/TokenRouter/ent/providergroup"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
)

// relogin.go reads email-scoped provider candidates and restores the settings
// captured by a workspace relogin task. The service compares each candidate's
// complete workspace and user identity before choosing a replacement; the
// repository's email query supplies candidates rather than enforcing a unique
// account per email. The restoration transaction locks the selected replacement
// and its group memberships before checking the expected credential and settings.
//
// Captured proxy selection is restored with the other scheduling settings,
// including a captured direct connection. Checkpoints created before proxy
// capture preserve the replacement's proxy. Group changes and the scheduling
// event share the transaction, and cache publication follows its successful
// commit so subsequent requests observe the saved configuration.

// FindReloginProviders 在未删除的 OpenAI OAuth 提供商中按完整邮箱查找。
func (r *ProviderStore) FindReloginProviders(ctx context.Context, email string) ([]providercore.Record, error) {
	matches, err := r.client.Provider.Query().
		Where(
			dbprovider.DeletedAtIsNil(),
			dbprovider.PlatformEQ(providercore.PlatformOpenAI),
			dbprovider.TypeEQ(providercore.ProviderTypeOAuth),
			dbprovider.Or(
				dbprovider.NameContainsFold(email),
				func(s *entsql.Selector) {
					s.Where(entsql.P(func(b *entsql.Builder) {
						b.WriteString("lower(btrim(").Ident(s.C(dbprovider.FieldCredentials)).WriteString(" ->> 'email')) = ").Arg(email)
						b.WriteString(" OR lower(btrim(").Ident(s.C(dbprovider.FieldExtra)).WriteString(" ->> 'email')) = ").Arg(email)
					}))
				},
			),
		).
		All(ctx)
	if err != nil {
		return nil, err
	}
	confirmed := matches[:0]
	for _, candidate := range matches {
		if providercore.MatchesReloginEmail(r.recordFromEntity(candidate), email) {
			confirmed = append(confirmed, candidate)
		}
	}
	return r.RecordsFromEntities(ctx, confirmed)
}

// RestoreReloginSettings restores one identity-checked replacement under a row
// lock. The supplied credential version and expected settings must still match
// the stored record and locked group memberships, otherwise the operation
// returns false without applying desired settings. A captured proxy participates
// in both comparison and restoration, while legacy checkpoints retain the
// replacement's current proxy. The transaction saves provider fields, group
// associations, and the scheduling event before publishing the refreshed cache.
func (r *ProviderStore) RestoreReloginSettings(
	ctx context.Context,
	id int64,
	email, credentialVersion string,
	expected, desired providercore.ReloginSettings,
) (bool, error) {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	client := tx.Client()
	entity, err := client.Provider.Query().
		Where(dbprovider.IDEQ(id), dbprovider.DeletedAtIsNil()).
		ForUpdate().
		Only(ctx)
	if dbent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	current := r.recordFromEntity(entity)
	if current.Status != providercore.StatusActive || !providercore.MatchesReloginEmail(current, email) ||
		credentialVersion == "" || providercore.RefreshCredentialIdentity(current) != credentialVersion {
		return false, nil
	}
	groups, err := client.ProviderGroup.Query().
		Where(dbprovidergroup.ProviderIDEQ(id)).
		Order(dbent.Asc(dbprovidergroup.FieldGroupID)).
		ForUpdate().
		All(ctx)
	if err != nil {
		return false, err
	}
	for _, group := range groups {
		current.GroupIDs = append(current.GroupIDs, group.GroupID)
	}
	if !expected.Matches(current) {
		return false, nil
	}

	// 到期判断使用写入事务开始调度配置时的时钟。
	schedulable := desired.Schedulable && (desired.ExpiresAt == nil || r.options.Now().Before(*desired.ExpiresAt))
	update := client.Provider.UpdateOneID(id).
		SetPriority(desired.Priority).
		SetConcurrency(desired.Concurrency).
		SetAutoPauseOnExpired(desired.AutoPauseOnExpired).
		SetSchedulable(schedulable)
	if desired.LoadFactor == nil {
		update.ClearLoadFactor()
	} else {
		update.SetLoadFactor(*desired.LoadFactor)
	}
	// Proxy capture distinguishes intentional direct egress from legacy task
	// settings, which retain the replacement's current proxy when no observation exists.
	if desired.ProxyCaptured {
		if desired.ProxyID == nil {
			update.ClearProxyID()
		} else {
			update.SetProxyID(*desired.ProxyID)
		}
	}
	if desired.ExpiresAt == nil {
		update.ClearExpiresAt()
	} else {
		update.SetExpiresAt(*desired.ExpiresAt)
	}
	if _, err := update.Save(ctx); err != nil {
		return false, err
	}

	if !slices.Equal(current.GroupIDs, desired.GroupIDs) {
		if err := replaceReloginGroups(ctx, client, id, current.GroupIDs, desired.GroupIDs); err != nil {
			return false, err
		}
	}
	if err := r.publish(ctx, client, id, MergeGroupIDs(current.GroupIDs, desired.GroupIDs)); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	r.afterChangeDetached(ctx, id)
	return true, nil
}

func replaceReloginGroups(ctx context.Context, client *dbent.Client, id int64, current, desired []int64) error {
	toRemove := make([]int64, 0, len(current))
	for _, groupID := range current {
		if !slices.Contains(desired, groupID) {
			toRemove = append(toRemove, groupID)
		}
	}
	if len(toRemove) > 0 {
		if _, err := client.ProviderGroup.Delete().
			Where(dbprovidergroup.ProviderIDEQ(id), dbprovidergroup.GroupIDIn(toRemove...)).
			Exec(ctx); err != nil {
			return err
		}
	}
	toAdd := make([]*dbent.ProviderGroupCreate, 0, len(desired))
	for _, groupID := range desired {
		if !slices.Contains(current, groupID) {
			toAdd = append(toAdd, client.ProviderGroup.Create().SetProviderID(id).SetGroupID(groupID))
		}
	}
	if len(toAdd) > 0 {
		_, err := client.ProviderGroup.CreateBulk(toAdd...).Save(ctx)
		return err
	}
	return nil
}
