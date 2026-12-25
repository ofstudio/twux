package store

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ofstudio/twux/internal/models"
)

func TestVKAccount(t *testing.T) {
	s := testStore(t)

	user, err := s.UserUpsert("alice")
	require.NoError(t, err)

	// Not connected yet
	_, err = s.VKAccountGet(user.ID)
	require.ErrorIs(t, err, ErrNotFound)

	// Connect
	account := models.VKAccount{
		UserID:     user.ID,
		VKUserID:   10001,
		Name:       "Олег Фомин",
		GroupsJSON: `[{"id":70448593,"name":"test"}]`,
		CreatedAt:  time.Now().Unix(),
		UpdatedAt:  time.Now().Unix(),
	}
	require.NoError(t, s.VKAccountUpsert(account))

	got, err := s.VKAccountGet(user.ID)
	require.NoError(t, err)
	require.Equal(t, int64(10001), got.VKUserID)
	require.Equal(t, `[{"id":70448593,"name":"test"}]`, got.GroupsJSON)
	require.Nil(t, got.OwnerID)

	// Reconnect keeps created_at, updates mutable fields and selected community
	ownerID := int64(-70448593)
	account.OwnerID = &ownerID
	account.VKUserID = 10002
	account.Name = "New Name"
	account.GroupsJSON = ""
	account.UpdatedAt++
	require.NoError(t, s.VKAccountUpsert(account))

	got, err = s.VKAccountGet(user.ID)
	require.NoError(t, err)
	require.Equal(t, int64(10002), got.VKUserID)
	require.Equal(t, "New Name", got.Name)
	require.Equal(t, "[]", got.GroupsJSON)
	require.Equal(t, account.CreatedAt, got.CreatedAt)
	require.Equal(t, account.UpdatedAt, got.UpdatedAt)
	require.NotNil(t, got.OwnerID)
	require.Equal(t, ownerID, *got.OwnerID)

	// Upsert can clear the selected community back to NULL
	account.OwnerID = nil
	require.NoError(t, s.VKAccountUpsert(account))
	got, err = s.VKAccountGet(user.ID)
	require.NoError(t, err)
	require.Nil(t, got.OwnerID)

	// Accounts of different users are isolated
	otherUser, err := s.UserUpsert("bob")
	require.NoError(t, err)
	_, err = s.VKAccountGet(otherUser.ID)
	require.ErrorIs(t, err, ErrNotFound)
}
