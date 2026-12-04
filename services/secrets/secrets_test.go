// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package secrets

import (
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unittest"
	secret_module "gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateSecretMetadata(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	scope := actions_model.BelongingScopeOwner(2)

	created, createdFlag, err := CreateOrUpdateSecret(ctx, scope, "META_OLD", "ciphertext-value", "old description")
	require.NoError(t, err)
	assert.True(t, createdFlag)
	secretID := created.ID

	load := func() *secret_model.Secret {
		return unittest.AssertExistsAndLoadBean(t, &secret_model.Secret{ID: secretID})
	}
	encryptedBefore := load().Data

	t.Run("KeepsEncryptedDataWhenRenaming", func(t *testing.T) {
		updated, err := UpdateSecretMetadata(ctx, scope, secretID, "meta_new", "new description")
		require.NoError(t, err)
		assert.Equal(t, "META_NEW", updated.Name)
		assert.Equal(t, "new description", updated.Description)

		stored := load()
		assert.Equal(t, encryptedBefore, stored.Data, "encrypted value must not be rewritten")
		decrypted, err := secret_module.DecryptSecret(setting.SecretKey, stored.Data)
		require.NoError(t, err)
		assert.Equal(t, "ciphertext-value", decrypted)
		unittest.AssertNotExistsBean(t, &secret_model.Secret{Name: "META_OLD"})
	})

	t.Run("CaseInsensitiveSameNameIsNoOp", func(t *testing.T) {
		_, err := UpdateSecretMetadata(ctx, scope, secretID, "meta_new", "desc only")
		require.NoError(t, err)
		assert.Equal(t, "desc only", load().Description)
		assert.Equal(t, encryptedBefore, load().Data)
	})

	t.Run("RejectsNameConflictInSameScope", func(t *testing.T) {
		_, _, err := CreateOrUpdateSecret(ctx, scope, "META_OTHER", "other", "")
		require.NoError(t, err)

		_, err = UpdateSecretMetadata(ctx, scope, secretID, "meta_other", "")
		require.Error(t, err)
		var conflict secret_model.ErrSecretNameConflict
		assert.ErrorAs(t, err, &conflict)
		assert.ErrorIs(t, err, util.ErrAlreadyExist)

		stored := load()
		assert.Equal(t, "META_NEW", stored.Name, "failed rename must not change the stored name")
		assert.Equal(t, encryptedBefore, stored.Data)
	})

	t.Run("SameNameAllowedInDifferentScope", func(t *testing.T) {
		otherScope := actions_model.BelongingScopeRepo(1)
		other, _, err := CreateOrUpdateSecret(ctx, otherScope, "META_NEW", "repo-value", "")
		require.NoError(t, err)
		_, err = UpdateSecretMetadata(ctx, otherScope, other.ID, "meta_new", "repo desc")
		require.NoError(t, err)
	})

	t.Run("RejectsInvalidName", func(t *testing.T) {
		_, err := UpdateSecretMetadata(ctx, scope, secretID, "1BAD_NAME", "")
		assert.ErrorIs(t, err, util.ErrInvalidArgument)
		assert.Equal(t, "META_NEW", load().Name)
	})

	t.Run("TruncatesOverlongDescription", func(t *testing.T) {
		long := strings.Repeat("x", secret_model.SecretDescriptionMaxLength+10)
		updated, err := UpdateSecretMetadata(ctx, scope, secretID, "META_NEW", long)
		require.NoError(t, err)
		assert.Len(t, []rune(updated.Description), secret_model.SecretDescriptionMaxLength)
	})

	t.Run("UnknownSecretInScopeIsNotFound", func(t *testing.T) {
		_, err := UpdateSecretMetadata(ctx, scope, 999999, "WHATEVER", "")
		assert.ErrorIs(t, err, util.ErrNotExist)
	})

	t.Run("SecretFromAnotherScopeIsInvisible", func(t *testing.T) {
		_, err := UpdateSecretMetadata(ctx, actions_model.BelongingScopeOwner(3), secretID, "HACKED", "")
		assert.ErrorIs(t, err, util.ErrNotExist)
		assert.Equal(t, "META_NEW", load().Name)
	})

	// sanity check: the rename never duplicated rows, the conflict secret still exists
	ownerCount, err := db.Count[secret_model.Secret](ctx, secret_model.FindSecretsOptions{BelongingScope: scope})
	require.NoError(t, err)
	assert.Equal(t, int64(2), ownerCount)
	repoCount, err := db.Count[secret_model.Secret](ctx, secret_model.FindSecretsOptions{BelongingScope: actions_model.BelongingScopeRepo(1)})
	require.NoError(t, err)
	assert.Equal(t, int64(1), repoCount)
}
