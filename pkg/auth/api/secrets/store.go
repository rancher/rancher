package secrets

import (
	"fmt"
	"strings"

	"github.com/rancher/rancher/pkg/auth/providers/common"
	"github.com/rancher/rancher/pkg/norman/types"
	"github.com/rancher/rancher/pkg/norman/types/convert"
	"github.com/rancher/rancher/pkg/norman/types/values"
	wcorev1 "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
)

func Wrap(store types.Store, secrets wcorev1.SecretController) types.Store {
	return &Store{
		Store:   store,
		Secrets: secrets,
	}
}

type Store struct {
	types.Store
	Secrets wcorev1.SecretController
}

func (s *Store) Update(apiContext *types.APIContext, schema *types.Schema, data map[string]interface{}, id string) (map[string]interface{}, error) {
	authType, found := values.GetValue(data, "type")
	if !found {
		return nil, fmt.Errorf("invalid data for auth store update")
	}

	kind := convert.ToString(authType)
	prefix := common.SecretNamePrefix(id, kind)
	fields, ok := TypeToFields[kind]
	subFields, subOk := SubTypeToFields[kind]
	if !ok && !subOk {
		return s.Store.Update(apiContext, schema, data, id)
	}

	var err error
	for _, field := range fields {
		if val, ok := data[field]; ok {
			data[field], err = s.CreateOrUpdateSecrets(convert.ToString(val), field, prefix)
			if err != nil {
				return nil, err
			}
		}
	}

	// subfields for embedded configs, see saml group search using openldap
	for subField, subFieldList := range subFields {
		if subData, ok := data[subField]; ok {
			subData, casteOk := subData.(map[string]interface{})
			if !casteOk {
				continue
			}
			for _, field := range subFieldList {
				if val, ok := subData[field]; ok {
					subData[field], err = s.CreateOrUpdateSecrets(convert.ToString(val), field, prefix)
					if err != nil {
						return nil, err
					}
				}
			}
		}
	}

	return s.Store.Update(apiContext, schema, data, id)
}

func (s *Store) CreateOrUpdateSecrets(value, field, prefix string) (string, error) {
	name, err := common.CreateOrUpdateSecrets(s.Secrets, value, strings.ToLower(field), prefix)
	if err != nil {
		return "", fmt.Errorf("error creating secret %s: %w", name, err)
	}

	return name, nil
}
