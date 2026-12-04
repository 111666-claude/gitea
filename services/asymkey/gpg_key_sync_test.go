// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package asymkey

import (
	"strings"
	"testing"

	asymkey_model "gitea.dev/models/asymkey"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// generateTestGPGKey creates an Ed25519 certificate with the given UID email and returns
// its primary key ID and ASCII-armored public key.
func generateTestGPGKey(t *testing.T, name, email string) (keyID, armored string) {
	t.Helper()
	entity, err := openpgp.NewEntity(name, "", email, &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	require.NoError(t, err)
	var content strings.Builder
	writer, err := armor.Encode(&content, openpgp.PublicKeyType, nil)
	require.NoError(t, err)
	require.NoError(t, entity.Serialize(writer))
	require.NoError(t, writer.Close())
	return entity.PrimaryKey.KeyIdString(), content.String()
}

func gpgPrimaryKeyExists(t *testing.T, keyID string) bool {
	t.Helper()
	keys, err := asymkey_model.FindGPGKeyWithSubKeys(t.Context(), keyID)
	require.NoError(t, err)
	for _, key := range keys {
		if key.PrimaryKeyID == "" {
			return true
		}
	}
	return false
}

func TestSynchronizeGPGKeys(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}) // user2@example.com activated
	user1 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}) // user1@example.com activated

	const sourceID, otherSourceID int64 = 4631, 4632

	manualID, manualKey := generateTestGPGKey(t, "Manual User", "user2@example.com")
	managedID1, managedKey1 := generateTestGPGKey(t, "Managed One", "user2@example.com")
	managedID2, managedKey2 := generateTestGPGKey(t, "Managed Two", "user2@example.com")
	otherSourceIDKeyID, otherSourceKey := generateTestGPGKey(t, "Other Source", "user2@example.com")
	otherUserID, otherUserKey := generateTestGPGKey(t, "Same Name Other User", "user1@example.com")
	wrongEmailID, wrongEmailKey := generateTestGPGKey(t, "Wrong Email", "nobody@example.com")

	// A key uploaded by the user is untagged (LoginSourceID == 0).
	_, err := asymkey_model.AddGPGKey(ctx, user2.ID, manualKey, "", "")
	require.NoError(t, err)
	// A key managed by a different source must stay out of this source's reconciliation.
	require.NoError(t, SynchronizeGPGKeys(ctx, user2, otherSourceID, []string{otherSourceKey}))
	otherRow := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: otherSourceIDKeyID, PrimaryKeyID: ""})
	assert.Equal(t, otherSourceID, otherRow.LoginSourceID)

	// First synchronization: one managed key. Duplicates in the claim are harmless.
	require.NoError(t, SynchronizeGPGKeys(ctx, user2, sourceID, []string{managedKey1, managedKey1}))
	managedRow := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: managedID1, PrimaryKeyID: ""})
	assert.Equal(t, sourceID, managedRow.LoginSourceID)
	assert.False(t, managedRow.Verified)
	require.NoError(t, managedRow.LoadSubKeys(ctx))
	require.Len(t, managedRow.SubsKey, 1)
	roundtrip, err := asymkey_model.GPGKeyToEntity(ctx, managedRow)
	require.NoError(t, err)
	assert.Equal(t, managedID1, roundtrip.PrimaryKey.KeyIdString())

	// A malformed batch (bad armor or an identity without a matching account email) must
	// abort before any change: the previous managed key and its row stay exactly as they were.
	beforeRow := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: managedID1, PrimaryKeyID: ""})
	err = SynchronizeGPGKeys(ctx, user2, sourceID, []string{managedKey1, "not an armored GPG key"})
	require.Error(t, err)
	assert.Equal(t, beforeRow.ID, unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: managedID1, PrimaryKeyID: ""}).ID)
	require.Error(t, SynchronizeGPGKeys(ctx, user2, sourceID, []string{managedKey2, wrongEmailKey}))
	assert.False(t, gpgPrimaryKeyExists(t, managedID2), "rejected key must not be stored")
	assert.True(t, gpgPrimaryKeyExists(t, managedID1), "previous state must be unchanged after a failed parse")
	assert.Equal(t, beforeRow.ID, unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: managedID1, PrimaryKeyID: ""}).ID)
	unittest.AssertNotExistsBean(t, &asymkey_model.GPGKey{KeyID: wrongEmailID})

	// Key rotation: the old certificate (primary, subkey and import material) is removed and
	// the new one is stored under the same source. Manual and other-source keys are untouched.
	oldSubkeyID := managedRow.SubsKey[0].KeyID
	require.NoError(t, SynchronizeGPGKeys(ctx, user2, sourceID, []string{managedKey2}))
	unittest.AssertNotExistsBean(t, &asymkey_model.GPGKey{KeyID: managedID1})
	unittest.AssertNotExistsBean(t, &asymkey_model.GPGKey{KeyID: oldSubkeyID})
	_, err = asymkey_model.GetGPGImportByKeyID(ctx, managedID1)
	assert.True(t, asymkey_model.IsErrGPGKeyImportNotExist(err))
	newRow := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: managedID2, PrimaryKeyID: ""})
	assert.Equal(t, sourceID, newRow.LoginSourceID)

	// The same source can manage keys for a second (same-named) account independently.
	require.NoError(t, SynchronizeGPGKeys(ctx, user1, sourceID, []string{otherUserKey}))
	otherUserRow := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: otherUserID, PrimaryKeyID: ""})
	assert.Equal(t, user1.ID, otherUserRow.OwnerID)
	assert.Equal(t, sourceID, otherUserRow.LoginSourceID)
	// User 2's rotated key must not have moved to user 1.
	unittest.AssertNotExistsBean(t, &asymkey_model.GPGKey{OwnerID: user1.ID, KeyID: managedID2})

	// Revocation: an empty claim clears only this source's keys for user 2.
	require.NoError(t, SynchronizeGPGKeys(ctx, user2, sourceID, nil))
	assert.False(t, gpgPrimaryKeyExists(t, managedID2))
	_, err = asymkey_model.GetGPGImportByKeyID(ctx, managedID2)
	assert.True(t, asymkey_model.IsErrGPGKeyImportNotExist(err))
	// Manual and other-source keys, and the second user's key, all survive.
	assert.True(t, gpgPrimaryKeyExists(t, manualID))
	assert.True(t, gpgPrimaryKeyExists(t, otherSourceIDKeyID))
	assert.True(t, gpgPrimaryKeyExists(t, otherUserID))
	manualRow := unittest.AssertExistsAndLoadBean(t, &asymkey_model.GPGKey{KeyID: manualID, PrimaryKeyID: ""})
	assert.Equal(t, int64(0), manualRow.LoginSourceID)
}
