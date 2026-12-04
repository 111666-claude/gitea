// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package asymkey

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	asymkey_model "gitea.dev/models/asymkey"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/services/audit"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"xorm.io/builder"
)

// armorGPGPublicKey serializes an entity with a stable packet order. OpenPGP stores
// identities in a map, so entity.Serialize would emit UIDs in random order and make an
// unchanged certificate look different on every synchronization.
func armorGPGPublicKey(entity *openpgp.Entity) (string, error) {
	var content strings.Builder
	writer, err := armor.Encode(&content, openpgp.PublicKeyType, nil)
	if err != nil {
		return "", err
	}
	packets := []interface{ Serialize(io.Writer) error }{entity.PrimaryKey}
	for _, sig := range entity.Revocations {
		packets = append(packets, sig)
	}
	for _, sig := range entity.Signatures {
		packets = append(packets, sig)
	}
	for _, name := range slices.Sorted(maps.Keys(entity.Identities)) {
		identity := entity.Identities[name]
		packets = append(packets, identity.UserId)
		for _, sig := range identity.Signatures {
			packets = append(packets, sig)
		}
	}
	for _, sub := range entity.Subkeys {
		packets = append(packets, sub.PublicKey)
		for _, sig := range sub.Revocations {
			packets = append(packets, sig)
		}
		packets = append(packets, sub.Sig)
	}
	for _, packet := range packets {
		if err := packet.Serialize(writer); err != nil {
			return "", err
		}
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	return content.String(), nil
}

// SynchronizeGPGKeys reconciles the GPG certificates managed by one authentication source
// for one user. The source-managed set becomes exactly armoredKeys: managed certificates
// missing from the claim are removed, new ones are added and changed ones are refreshed.
// Keys uploaded by the user (LoginSourceID == 0) or managed by another source are never
// touched. Any unparsable certificate or identity without a matching activated email aborts
// the synchronization before the database is changed, so a bad claim keeps the old state.
func SynchronizeGPGKeys(ctx context.Context, user *user_model.User, sourceID int64, armoredKeys []string) error {
	if user == nil || user.ID <= 0 || sourceID <= 0 {
		return errors.New("GPG key synchronization requires a user and an authentication source")
	}

	// Validate the whole claim before taking the lock or writing anything.
	desired := make(map[string]*openpgp.Entity)
	for _, value := range armoredKeys {
		if strings.TrimSpace(value) == "" {
			continue
		}
		entities, err := asymkey_model.CheckArmoredGPGKeyString(value)
		if err != nil {
			return fmt.Errorf("parse GPG key from authentication source %d for user %d: %w", sourceID, user.ID, err)
		}
		for _, entity := range entities {
			keyID := entity.PrimaryKey.KeyIdString()
			if _, err := asymkey_model.ParseGPGKeyForSource(ctx, user.ID, entity); err != nil {
				return fmt.Errorf("validate GPG key %s for user %d: %w", keyID, user.ID, err)
			}
			desired[keyID] = entity
		}
	}

	// Sign-in and another synchronization can reconcile the same user concurrently.
	release, err := globallock.Lock(ctx, fmt.Sprintf("gpg_key_sync_%d", user.ID))
	if err != nil {
		return err
	}
	defer release()

	actor := user_model.NewAuthSourceUser()

	return db.WithTx(ctx, func(ctx context.Context) error {
		managed, err := db.Find[asymkey_model.GPGKey](ctx, asymkey_model.FindGPGKeyOptions{
			OwnerID:       user.ID,
			LoginSourceID: sourceID,
		})
		if err != nil {
			return err
		}

		// Revoke source-managed certificates that the claim no longer carries.
		for _, key := range managed {
			if _, present := desired[key.KeyID]; present {
				continue
			}
			if err := asymkey_model.DeleteGPGKey(ctx, user, key.ID); err != nil {
				return err
			}
			audit.RecordAs(ctx, actor, audit_model.UserKeyGPGRemove, user, "gpg_key_id", key.KeyID)
		}

		for keyID, entity := range desired {
			existing, found, err := db.Get[asymkey_model.GPGKey](ctx, builder.Eq{
				"key_id":         keyID,
				"primary_key_id": "",
			})
			if err != nil {
				return err
			}
			if found && existing.OwnerID != user.ID {
				// The same certificate is registered to another account; never move or overwrite it.
				return asymkey_model.ErrGPGKeyIDAlreadyUsed{KeyID: keyID}
			}
			if found && existing.LoginSourceID != sourceID {
				// A manually uploaded key or one managed by another source keeps ownership.
				log.Warn("SynchronizeGPGKeys: skip GPG key %s for user %d owned by login source %d", keyID, user.ID, existing.LoginSourceID)
				continue
			}

			content, err := armorGPGPublicKey(entity)
			if err != nil {
				return err
			}
			if found {
				imported, err := asymkey_model.GetGPGImportByKeyID(ctx, keyID)
				if err != nil && !asymkey_model.IsErrGPGKeyImportNotExist(err) {
					return err
				}
				if imported != nil && imported.Content == content {
					continue
				}
			}

			if err := asymkey_model.StoreGPGKeyFromSource(ctx, user.ID, sourceID, entity, content, existing); err != nil {
				return err
			}
			if found {
				audit.RecordAs(ctx, actor, audit_model.UserKeyGPGRemove, user, "gpg_key_id", keyID)
			}
			audit.RecordAs(ctx, actor, audit_model.UserKeyGPGAdd, user, "gpg_key_id", keyID)
		}
		return nil
	})
}
