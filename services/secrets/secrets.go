// Copyright 2023 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package secrets

import (
	"context"
	"strings"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/modules/util"
)

func CreateOrUpdateSecret(ctx context.Context, scope actions_model.BelongingScope, name, data, description string) (*secret_model.Secret, bool, error) {
	if err := ValidateName(name); err != nil {
		return nil, false, err
	}

	s, err := db.Find[secret_model.Secret](ctx, secret_model.FindSecretsOptions{BelongingScope: scope, Name: name})
	if err != nil {
		return nil, false, err
	}

	if len(s) == 0 {
		s, err := secret_model.InsertEncryptedSecret(ctx, scope, name, data, description)
		if err != nil {
			return nil, false, err
		}
		return s, true, nil
	}

	if err := secret_model.UpdateSecret(ctx, s[0].ID, data, description); err != nil {
		return nil, false, err
	}

	return s[0], false, nil
}

// UpdateSecretMetadata changes the name and/or description of an existing secret while keeping its encrypted value untouched.
func UpdateSecretMetadata(ctx context.Context, scope actions_model.BelongingScope, secretID int64, name, description string) (*secret_model.Secret, error) {
	if err := ValidateName(name); err != nil {
		return nil, err
	}

	secrets, err := db.Find[secret_model.Secret](ctx, secret_model.FindSecretsOptions{BelongingScope: scope, SecretID: secretID})
	if err != nil {
		return nil, err
	}
	if len(secrets) != 1 {
		return nil, secret_model.ErrSecretNotFound{}
	}
	secret := secrets[0]

	newName := strings.ToUpper(name)
	if newName != secret.Name {
		conflicts, err := db.Count[secret_model.Secret](ctx, secret_model.FindSecretsOptions{BelongingScope: scope, Name: newName})
		if err != nil {
			return nil, err
		}
		if conflicts > 0 {
			return nil, secret_model.ErrSecretNameConflict{Name: newName}
		}
		secret.Name = newName
	}
	secret.Description = util.TruncateRunes(description, secret_model.SecretDescriptionMaxLength)

	if err := secret_model.UpdateSecretMetadata(ctx, secret); err != nil {
		return nil, err
	}
	return secret, nil
}

func DeleteSecretByID(ctx context.Context, scope actions_model.BelongingScope, secretID int64) (*secret_model.Secret, error) {
	s, err := db.Find[secret_model.Secret](ctx, secret_model.FindSecretsOptions{BelongingScope: scope, SecretID: secretID})
	if err != nil {
		return nil, err
	}
	if len(s) != 1 {
		return nil, secret_model.ErrSecretNotFound{}
	}

	return s[0], deleteSecret(ctx, s[0])
}

func DeleteSecretByName(ctx context.Context, scope actions_model.BelongingScope, name string) (*secret_model.Secret, error) {
	s, err := db.Find[secret_model.Secret](ctx, secret_model.FindSecretsOptions{BelongingScope: scope, Name: name})
	if err != nil {
		return nil, err
	}
	if len(s) != 1 {
		return nil, secret_model.ErrSecretNotFound{}
	}

	return s[0], deleteSecret(ctx, s[0])
}

func deleteSecret(ctx context.Context, s *secret_model.Secret) error {
	if _, err := db.DeleteByID[secret_model.Secret](ctx, s.ID); err != nil {
		return err
	}
	return nil
}
