package postgres

import (
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
)

// TestGetKeyGroupRates reads several group prices in one statement. The
// payer restriction must preserve groups with no user rate and distinguish
// those rows from explicit overrides equal to the base.
func TestGetKeyGroupRates(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	store := NewUserGroupRateRepository(db)
	empty, err := store.GetKeyGroupRates(t.Context(), 12, nil)
	require.NoError(t, err)
	require.Empty(t, empty)

	rows := sqlmock.NewRows([]string{"id", "name", "description", "is_exclusive", "group_rate", "user_rate"}).
		AddRow(7, "Standard", "", false, "0.07", nil).
		AddRow(8, "Special", "Members", true, "0.07", "0.03").
		AddRow(9, "Equal", "", false, "0.03", "0.03")
	mock.ExpectQuery(`FROM groups AS g LEFT JOIN user_group_rate_multipliers AS u ON u.group_id = g.id AND u.user_id = \$1 WHERE g.id = ANY\(\$2\) AND g.deleted_at IS NULL AND g.status = \$3`).
		WithArgs(int64(12), "{8,7,9,10}", "active").
		WillReturnRows(rows).
		RowsWillBeClosed()
	mock.ExpectClose()

	got, err := store.GetKeyGroupRates(t.Context(), 12, []int64{8, 7, 9, 10})
	require.NoError(t, err)
	require.Equal(t, map[int64]billing.KeyGroupRate{
		7: {Name: "Standard", GroupRate: 0.07},
		8: {Name: "Special", Description: "Members", IsExclusive: true, GroupRate: 0.07, UserRate: new(0.03)},
		9: {Name: "Equal", GroupRate: 0.03, UserRate: new(0.03)},
	}, got)
	require.NoError(t, db.Close())
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestGetKeyGroupRatesRejectsPartialRows interrupts a composite rate read
// after the first group. No prefix may receive a price from the incomplete
// database result.
func TestGetKeyGroupRatesRejectsPartialRows(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	failure := errors.New("rate read interrupted")
	rows := sqlmock.NewRows([]string{"id", "name", "description", "is_exclusive", "group_rate", "user_rate"}).
		AddRow(7, "First", "", false, 0.07, nil).
		AddRow(8, "Second", "", false, 0.07, nil).
		RowError(1, failure)
	mock.ExpectQuery("FROM groups AS g").WillReturnRows(rows).RowsWillBeClosed()
	mock.ExpectClose()

	got, err := NewUserGroupRateRepository(db).GetKeyGroupRates(t.Context(), 12, []int64{7, 8})
	require.ErrorIs(t, err, failure)
	require.Nil(t, got)
	require.NoError(t, db.Close())
	require.NoError(t, mock.ExpectationsWereMet())
}
