package activedirectory

import (
	"crypto/x509"
	"fmt"
	"reflect"
	"strings"

	ldapv3 "github.com/go-ldap/ldap/v3"
	"github.com/pkg/errors"
	"github.com/rancher/apiserver/pkg/apierror"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/providers/common"
	"github.com/rancher/rancher/pkg/auth/providers/common/ldap"
	"github.com/rancher/rancher/pkg/norman/httperror"
	"github.com/rancher/wrangler/v3/pkg/schemas/validation"
	"github.com/sirupsen/logrus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var defaultUserAttributes = []string{MemberOfAttribute, ObjectClass, ObjectGUIDAttribute}

func (p *adProvider) loginUser(lConn ldapv3.Client, credentials *v3.BasicLogin, config *v3.ActiveDirectoryConfig) (v3.Principal, []v3.Principal, error) {
	logrus.Debug("Now generating Ldap token")

	password := credentials.Password
	if password == "" {
		return v3.Principal{}, nil, apierror.NewAPIError(validation.MissingRequired, "password not provided")
	}

	sAMAccountName := credentials.Username
	if strings.Contains(credentials.Username, `\`) {
		sAMAccountName = strings.SplitN(credentials.Username, `\`, 2)[1]
	}

	err := ldap.AuthenticateServiceAccountUser(config.ServiceAccountPassword, config.ServiceAccountUsername, config.DefaultLoginDomain, lConn)
	if err != nil {
		return v3.Principal{}, nil, err
	}

	if config.UserLoginFilter != "" {
		// Make sure user login filter contains a valid LDAP query expression
		// before interpolating it into the search filter.
		if _, err = ldapv3.CompileFilter(config.UserLoginFilter); err != nil {
			return v3.Principal{}, nil, apierror.WrapAPIError(err, validation.InvalidOption, "invalid userLoginFilter")
		}
	}

	filter := fmt.Sprintf(
		"(&(%s=%s)%s)",
		ldap.SanitizeAttr(config.UserLoginAttribute),
		ldapv3.EscapeFilter(sAMAccountName),
		config.UserLoginFilter,
	)
	logrus.Debugf("LDAP Search query: {%s}", filter)

	searchRequest := ldap.NewWholeSubtreeSearchRequest(
		config.UserSearchBase,
		filter,
		config.GetUserSearchAttributes(defaultUserAttributes...),
	)

	result, err := lConn.Search(searchRequest)
	if err == nil {
		if nEntries := len(result.Entries); nEntries < 1 {
			err = fmt.Errorf("cannot locate user information for %s", searchRequest.Filter)
		} else if nEntries > 1 {
			err = fmt.Errorf("ldap user search found more than one result")
		}
	}
	if err != nil {
		return v3.Principal{}, nil, apierror.WrapAPIError(err, validation.Unauthorized, "Unauthorized")
	}

	logrus.Debug("Binding username password")
	externalID := ldap.GetUserExternalID(credentials.Username, config.DefaultLoginDomain)
	err = lConn.Bind(externalID, password)
	if err != nil {
		if ldapv3.IsErrorWithCode(err, ldapv3.LDAPResultInvalidCredentials) {
			return v3.Principal{}, nil, apierror.WrapAPIError(err, validation.Unauthorized, "Unauthorized")
		}
		return v3.Principal{}, nil, apierror.WrapAPIError(err, validation.ServerError, "server error while authenticating")
	}

	userPrincipal, groupPrincipals, err := p.getPrincipalsFromSearchResult(lConn, config, result)
	if err != nil {
		if errors.Is(err, ldap.ErrIdentifierAttributeMissing) {
			logrus.Warnf("loginUser: %s", err)
			return v3.Principal{}, nil, apierror.WrapAPIError(err, validation.Unauthorized, "Unauthorized")
		}
		return v3.Principal{}, nil, err
	}

	allowed, err := p.userMGR.CheckAccess(config.AccessMode, config.AllowedPrincipalIDs, userPrincipal.Name, groupPrincipals)
	if err != nil {
		return v3.Principal{}, nil, err
	}
	if !allowed {
		return v3.Principal{}, nil, apierror.NewAPIError(validation.PermissionDenied, "Permission denied")
	}

	return userPrincipal, groupPrincipals, err
}

func (p *adProvider) RefetchGroupPrincipals(principalID, secret string) ([]v3.Principal, error) {
	configName, _, _, err := common.SplitPrincipalID(principalID)
	if err != nil {
		return nil, err
	}

	config, caPool, err := p.getActiveDirectoryConfig(configName)
	if err != nil {
		return nil, err
	}

	lConn, err := p.ldapConnection(config, caPool)
	if err != nil {
		return nil, err
	}
	defer lConn.Close()

	err = ldap.AuthenticateServiceAccountUser(config.ServiceAccountPassword, config.ServiceAccountUsername, config.DefaultLoginDomain, lConn)
	if err != nil {
		return nil, err
	}

	externalID, _, err := p.getDNAndScopeFromPrincipalID(principalID)
	if err != nil {
		return nil, err
	}

	var result *ldapv3.SearchResult
	if config.UserIDAttribute != "" {
		search := ldap.NewIdentifierSearchRequest(
			config.UserSearchBase,
			config.UserObjectClass,
			config.UserIDAttribute,
			externalID,
			config.GetUserSearchAttributes(defaultUserAttributes...),
		)
		result, err = lConn.Search(search)
		if err != nil {
			return nil, err
		}
		if len(result.Entries) < 1 {
			return nil, &common.NonTransientError{Err: apierror.NewAPIError(validation.NotFound, fmt.Sprintf("%s=%s not found", config.UserIDAttribute, externalID))}
		}
	} else {
		logrus.Debugf("LDAP Refetch principals base DN: {%s}", externalID)
		search := ldap.NewBaseObjectSearchRequest(
			externalID,
			fmt.Sprintf("(%s=%s)", ObjectClass, ldap.SanitizeAttr(config.UserObjectClass)),
			config.GetUserSearchAttributes(defaultUserAttributes...),
		)
		result, err = lConn.Search(search)
		if err != nil {
			if ldapErr, ok := err.(*ldapv3.Error); ok && ldapErr.ResultCode == ldapv3.LDAPResultNoSuchObject {
				return nil, &common.NonTransientError{Err: apierror.NewAPIError(validation.NotFound, fmt.Sprintf("%s not found", externalID))}
			}
			return nil, err
		}
	}

	if nEntries := len(result.Entries); nEntries < 1 {
		return nil, fmt.Errorf("cannot locate user information for %s", externalID)
	} else if nEntries > 1 {
		return nil, fmt.Errorf("ldap user search found more than one result")
	}

	_, groupPrincipals, err := p.getPrincipalsFromSearchResult(lConn, config, result)
	if err != nil {
		return nil, err
	}

	return groupPrincipals, err
}

func (p *adProvider) UsesUserSecrets() bool      { return false }
func (p *adProvider) CanRefreshPrincipals() bool { return true }

func (p *adProvider) getPrincipalsFromSearchResult(lConn ldapv3.Client, config *v3.ActiveDirectoryConfig, result *ldapv3.SearchResult) (v3.Principal, []v3.Principal, error) {
	var (
		groupPrincipals       []v3.Principal
		userPrincipal         v3.Principal
		nonDupGroupPrincipals []v3.Principal
		nestedGroupPrincipals []v3.Principal
	)

	groupMap := make(map[string]bool)
	entry := result.Entries[0]

	if !p.permissionCheck(entry.Attributes, config) {
		return v3.Principal{}, nil, fmt.Errorf("permission denied")
	}

	memberOf := entry.GetAttributeValues(MemberOfAttribute)

	logrus.Debugf("ADConstants userMemberAttribute() {%v}", MemberOfAttribute)
	logrus.Debugf("SearchResult memberOf attribute {%s}", memberOf)

	isType := false
	objectClass := entry.GetAttributeValues(ObjectClass)
	for _, obj := range objectClass {
		if strings.EqualFold(string(obj), config.UserObjectClass) {
			isType = true
		}
	}
	if !isType {
		return v3.Principal{}, nil, nil
	}

	user, err := ldap.AttributesToPrincipal(entry.Attributes, result.Entries[0].DN, userScope(config), ProviderName, config.UserObjectClass, config.UserNameAttribute, config.UserLoginAttribute, config.GroupObjectClass, config.GroupNameAttribute, config.UserIDAttribute)
	if err != nil {
		return userPrincipal, groupPrincipals, err
	}

	userPrincipal = *user
	userPrincipal.Me = true

	if len(memberOf) != 0 {
		for i := 0; i < len(memberOf); i += 50 {
			batch := memberOf[i:min(i+50, len(memberOf))]
			filter := fmt.Sprintf("(%s=%s)", ObjectClass, ldap.SanitizeAttr(config.GroupObjectClass))
			query := "(|"
			for _, attrib := range batch {
				query += fmt.Sprintf("(distinguishedName=%s)", ldapv3.EscapeFilter(attrib))
			}
			query += ")"
			query = fmt.Sprintf("(&%s%s)", filter, query)

			logrus.Debugf("AD: Query for pulling user's groups: %v", query)
			searchDomain := config.UserSearchBase
			if config.GroupSearchBase != "" {
				searchDomain = config.GroupSearchBase
			}

			groupPrincipalListBatch, err := p.getGroupPrincipalsFromSearch(lConn, config, searchDomain, query, batch)
			if err != nil {
				return userPrincipal, groupPrincipals, err
			}
			groupPrincipals = append(groupPrincipals, groupPrincipalListBatch...)
		}
	}

	if config.NestedGroupMembershipEnabled != nil && *config.NestedGroupMembershipEnabled {
		searchDomain := config.UserSearchBase
		if config.GroupSearchBase != "" {
			searchDomain = config.GroupSearchBase
		}
		// config.GroupMemberMappingAttribute is a required field post 2.0.1, so if an upgraded setup doesn't have its value, we set it to `member`
		if config.GroupMemberMappingAttribute == "" {
			config.GroupMemberMappingAttribute = "member"
		}

		// Handling nestedgroups: tracing from down to top in order to find the parent groups, parent parent groups, and so on...
		// When traversing up, we note down all the parent groups and add them to groupPrincipals
		commonConfig := ldap.ConfigAttributes{
			GroupMemberMappingAttribute: config.GroupMemberMappingAttribute,
			GroupNameAttribute:          config.GroupNameAttribute,
			GroupObjectClass:            config.GroupObjectClass,
			GroupSearchAttribute:        config.GroupSearchAttribute,
			ObjectClass:                 ObjectClass,
			ProviderName:                ProviderName,
			UserLoginAttribute:          config.UserLoginAttribute,
			UserNameAttribute:           config.UserNameAttribute,
			UserObjectClass:             config.UserObjectClass,
			GroupIDAttribute:            config.GroupIDAttribute,
		}
		searchAttributes := []string{MemberOfAttribute, ObjectClass, config.GroupObjectClass, config.UserLoginAttribute, config.GroupNameAttribute,
			config.GroupSearchAttribute}
		for _, groupPrincipal := range groupPrincipals {
			err = ldap.GatherParentGroups(groupPrincipal, searchDomain, groupScope(config), &commonConfig, lConn, groupMap, &nestedGroupPrincipals, searchAttributes)
			if err != nil {
				return userPrincipal, groupPrincipals, nil
			}
		}
		nonDupGroupPrincipals = ldap.FindNonDuplicateBetweenGroupPrincipals(nestedGroupPrincipals, groupPrincipals, []v3.Principal{})
		groupPrincipals = append(groupPrincipals, nonDupGroupPrincipals...)
	}

	return userPrincipal, groupPrincipals, nil
}

func (p *adProvider) getGroupPrincipalsFromSearch(
	lConn ldapv3.Client,
	config *v3.ActiveDirectoryConfig,
	searchBase string,
	filter string,
	groupDN []string,
) ([]v3.Principal, error) {
	var groupPrincipals []v3.Principal
	var nilPrincipal []v3.Principal

	search := ldap.NewWholeSubtreeSearchRequest(
		searchBase,
		filter,
		config.GetGroupSearchAttributes(ObjectClass),
	)

	serviceAccountUsername := ldap.GetUserExternalID(config.ServiceAccountUsername, config.DefaultLoginDomain)
	err := lConn.Bind(serviceAccountUsername, config.ServiceAccountPassword)

	if err != nil {
		if ldapv3.IsErrorWithCode(err, ldapv3.LDAPResultInvalidCredentials) && config.Enabled && config.GroupIDAttribute == "" {
			// If bind fails because service account password has changed, just return identities formed from groups in `memberOf`.
			// This is only possible when group principals are identified by DN.
			groupList := []v3.Principal{}
			for _, dn := range groupDN {
				grp := v3.Principal{
					ObjectMeta:    metav1.ObjectMeta{Name: groupScope(config) + "://" + dn},
					DisplayName:   dn,
					LoginName:     dn,
					PrincipalType: common.GroupPrincipalType,
					Provider:      ProviderName,
					MemberOf:      true,
				}
				groupList = append(groupList, grp)
			}
			return groupList, nil
		}
		return groupPrincipals, err
	}

	result, err := lConn.SearchWithPaging(search, 1000)
	if err != nil {
		return groupPrincipals, apierror.WrapAPIError(errors.Wrapf(err, "server returned error for search %s %s: %v", search.BaseDN, search.Filter, err), validation.ServerError, err.Error())
	}

	for _, e := range result.Entries {
		principal, err := ldap.AttributesToPrincipal(e.Attributes, e.DN, groupScope(config), ProviderName, config.UserObjectClass, config.UserNameAttribute, config.UserLoginAttribute, config.GroupObjectClass, config.GroupNameAttribute, config.GroupIDAttribute)
		if err != nil {
			logrus.Errorf("AD: Error in getting principal for group entry %v: %v", e, err)
			continue
		}
		if !reflect.DeepEqual(principal, nilPrincipal) {
			principal.MemberOf = true
			groupPrincipals = append(groupPrincipals, *principal)
		}
	}

	return groupPrincipals, nil
}

func (p *adProvider) getPrincipal(externalID string, scope string, config *v3.ActiveDirectoryConfig, caPool *x509.CertPool) (*v3.Principal, error) {
	identifierAttr := p.identifierAttributeForScope(config, scope)
	if identifierAttr != "" {
		return p.getPrincipalByAttribute(externalID, scope, identifierAttr, config, caPool)
	}

	var search *ldapv3.SearchRequest
	var filter string
	if !isValidScope(config, scope) {
		return nil, fmt.Errorf("invalid scope %s", scope)
	}

	var attribs []*ldapv3.EntryAttribute
	object, err := ldapv3.ParseDN(externalID)
	if err != nil {
		return nil, err
	}
	for _, rdns := range object.RDNs {
		for _, attr := range rdns.Attributes {
			entryAttr := ldapv3.NewEntryAttribute(attr.Type, []string{attr.Value})
			attribs = append(attribs, entryAttr)
		}
	}

	if !ldap.IsType(attribs, scope) && !p.permissionCheck(attribs, config) {
		logrus.Errorf("Failed to get object %s", externalID)
		return nil, nil
	}

	if strings.EqualFold(userScope(config), scope) {
		filter = fmt.Sprintf("(%s=%s)", ObjectClass, ldap.SanitizeAttr(config.UserObjectClass))
	} else {
		filter = fmt.Sprintf("(%s=%s)", ObjectClass, ldap.SanitizeAttr(config.GroupObjectClass))
	}

	logrus.Debugf("Query for getPrincipal(%s): %s", externalID, filter)
	lConn, err := p.ldapConnection(config, caPool)
	if err != nil {
		return nil, err
	}
	defer lConn.Close()

	serviceAccountUsername := ldap.GetUserExternalID(config.ServiceAccountUsername, config.DefaultLoginDomain)
	err = lConn.Bind(serviceAccountUsername, config.ServiceAccountPassword)
	if err != nil {
		if ldapv3.IsErrorWithCode(err, ldapv3.LDAPResultInvalidCredentials) && config.Enabled {
			var kind string
			if strings.EqualFold(userScope(config), scope) {
				kind = "user"
			} else if strings.EqualFold(groupScope(config), scope) {
				kind = "group"
			}
			principal := &v3.Principal{
				ObjectMeta:    metav1.ObjectMeta{Name: scope + "://" + externalID},
				DisplayName:   externalID,
				LoginName:     externalID,
				PrincipalType: kind,
			}

			return principal, nil
		}
		return nil, fmt.Errorf("activedirectory: error binding service account: %w", err)
	}

	var attrs []string
	if strings.EqualFold(userScope(config), scope) {
		attrs = config.GetUserSearchAttributes(defaultUserAttributes...)
	} else {
		attrs = config.GetGroupSearchAttributes(MemberOfAttribute, ObjectClass)
	}

	search = ldap.NewBaseObjectSearchRequest(
		externalID,
		filter,
		attrs,
	)

	result, err := lConn.Search(search)
	if err != nil {
		if ldapErr, ok := err.(*ldapv3.Error); ok && ldapErr.ResultCode == ldapv3.LDAPResultNoSuchObject {
			return nil, &common.NonTransientError{Err: httperror.NewAPIError(httperror.NotFound, fmt.Sprintf("%s not found", externalID))}
		}
		return nil, apierror.WrapAPIError(errors.Wrapf(err, "server returned error for search %v %v: %v", search.BaseDN, filter, err), validation.ServerError, "Internal server error")
	}

	if len(result.Entries) < 1 {
		return nil, fmt.Errorf("no identities can be retrieved")
	} else if len(result.Entries) > 1 {
		return nil, fmt.Errorf("more than one result found")
	}

	entry := result.Entries[0]
	entryAttributes := entry.Attributes
	if !p.permissionCheck(entry.Attributes, config) {
		return nil, fmt.Errorf("permission denied")
	}

	principal, err := ldap.AttributesToPrincipal(entryAttributes, externalID, scope, ProviderName, config.UserObjectClass, config.UserNameAttribute, config.UserLoginAttribute, config.GroupObjectClass, config.GroupNameAttribute, "")
	if err != nil {
		return nil, err
	}
	return principal, nil
}

func (p *adProvider) getPrincipalByAttribute(externalID, scope, identifierAttribute string, config *v3.ActiveDirectoryConfig, caPool *x509.CertPool) (*v3.Principal, error) {
	if !isValidScope(config, scope) {
		return nil, fmt.Errorf("invalid scope %s", scope)
	}

	lConn, err := p.ldapConnection(config, caPool)
	if err != nil {
		return nil, err
	}
	defer lConn.Close()

	serviceAccountUsername := ldap.GetUserExternalID(config.ServiceAccountUsername, config.DefaultLoginDomain)
	err = lConn.Bind(serviceAccountUsername, config.ServiceAccountPassword)
	if err != nil {
		return nil, fmt.Errorf("activedirectory: error binding service account: %w", err)
	}

	return p.searchPrincipalByAttribute(lConn, externalID, scope, identifierAttribute, config)
}

func (p *adProvider) searchPrincipalByAttribute(lConn ldapv3.Client, externalID, scope, identifierAttribute string, config *v3.ActiveDirectoryConfig) (*v3.Principal, error) {
	var search *ldapv3.SearchRequest
	if strings.EqualFold(userScope(config), scope) {
		search = ldap.NewIdentifierSearchRequest(
			config.UserSearchBase,
			config.UserObjectClass,
			identifierAttribute,
			externalID,
			config.GetUserSearchAttributes(defaultUserAttributes...),
		)
	} else {
		searchBase := config.UserSearchBase
		if config.GroupSearchBase != "" {
			searchBase = config.GroupSearchBase
		}
		search = ldap.NewIdentifierSearchRequest(
			searchBase,
			config.GroupObjectClass,
			identifierAttribute,
			externalID,
			config.GetGroupSearchAttributes(MemberOfAttribute, ObjectClass),
		)
	}

	result, err := lConn.Search(search)
	if err != nil {
		return nil, fmt.Errorf("activedirectory: error searching for %s=%s: %w", identifierAttribute, externalID, err)
	}

	if len(result.Entries) < 1 {
		return nil, &common.NonTransientError{Err: httperror.NewAPIError(httperror.NotFound, fmt.Sprintf("%s=%s not found", identifierAttribute, externalID))}
	} else if len(result.Entries) > 1 {
		return nil, httperror.NewAPIError(httperror.Conflict, fmt.Sprintf("multiple entries found for %s=%s", identifierAttribute, externalID))
	}

	entry := result.Entries[0]
	if !p.permissionCheck(entry.Attributes, config) {
		return nil, fmt.Errorf("permission denied")
	}

	return ldap.AttributesToPrincipal(entry.Attributes, entry.DN, scope, ProviderName, config.UserObjectClass, config.UserNameAttribute, config.UserLoginAttribute, config.GroupObjectClass, config.GroupNameAttribute, identifierAttribute)
}

func (p *adProvider) identifierAttributeForScope(config *v3.ActiveDirectoryConfig, scope string) string {
	if strings.EqualFold(userScope(config), scope) {
		return config.UserIDAttribute
	}
	return config.GroupIDAttribute
}

func (p *adProvider) searchPrincipals(name, principalType string, config *v3.ActiveDirectoryConfig, lConn *ldapv3.Conn) ([]v3.Principal, error) {
	var principals []v3.Principal

	if principalType == "" || principalType == "user" {
		userPrincipals, err := p.searchUser(name, config, lConn)
		if err != nil {
			return nil, err
		}
		principals = append(principals, userPrincipals...)
	}

	if principalType == "" || principalType == "group" {
		groupPrincipals, err := p.searchGroup(name, config, lConn)
		if err != nil {
			return nil, err
		}
		principals = append(principals, groupPrincipals...)
	}

	return principals, nil
}

func (p *adProvider) searchUser(name string, config *v3.ActiveDirectoryConfig, lConn *ldapv3.Conn) ([]v3.Principal, error) {
	if config.UserSearchFilter != "" {
		// Make sure user search filter contains a valid LDAP query expression
		// before interpolating it into the search filter.
		if _, err := ldapv3.CompileFilter(config.UserSearchFilter); err != nil {
			return nil, fmt.Errorf("invalid user search filter")
		}
	}

	srchAttributes := strings.Split(config.UserSearchAttribute, "|")
	query := fmt.Sprintf("(&(%s=%s)", ObjectClass, config.UserObjectClass)
	srchAttrs := "(|"
	for _, attr := range srchAttributes {
		srchAttrs += fmt.Sprintf("(%s=%s*)", ldap.SanitizeAttr(attr), ldapv3.EscapeFilter(name))
	}
	// UserSearchFilter should follow AD search filter syntax, and be enclosed in parentheses
	query += srchAttrs + ")" + config.UserSearchFilter + ")"

	logrus.Debugf("LDAPProvider searchUser query: %s", query)
	return p.searchLdap(query, userScope(config), config, lConn)
}

func (p *adProvider) searchGroup(name string, config *v3.ActiveDirectoryConfig, lConn *ldapv3.Conn) ([]v3.Principal, error) {
	if config.GroupSearchFilter != "" {
		// Make sure group search filter contains a valid LDAP query expression
		// before interpolating it into the search filter.
		if _, err := ldapv3.CompileFilter(config.GroupSearchFilter); err != nil {
			return nil, fmt.Errorf("invalid group search filter")
		}
	}

	// GroupSearchFilter should follow AD search filter syntax, and enclosed in parentheses
	query := fmt.Sprintf(
		"(&(%s=%s)(%s=%s*)%s)",
		ObjectClass,
		ldap.SanitizeAttr(config.GroupObjectClass),
		ldap.SanitizeAttr(config.GroupSearchAttribute),
		ldapv3.EscapeFilter(name),
		config.GroupSearchFilter,
	)

	logrus.Debugf("LDAPProvider searchGroup query: %s", query)
	return p.searchLdap(query, groupScope(config), config, lConn)
}

func (p *adProvider) searchLdap(query string, scope string, config *v3.ActiveDirectoryConfig, lConn *ldapv3.Conn) ([]v3.Principal, error) {
	var principals []v3.Principal
	var search *ldapv3.SearchRequest

	searchDomain := config.UserSearchBase
	if strings.EqualFold(userScope(config), scope) {
		search = ldap.NewWholeSubtreeSearchRequest(
			searchDomain,
			query,
			config.GetUserSearchAttributes(defaultUserAttributes...),
		)
	} else {
		if config.GroupSearchBase != "" {
			searchDomain = config.GroupSearchBase
		}
		search = ldap.NewWholeSubtreeSearchRequest(
			searchDomain,
			query,
			config.GetGroupSearchAttributes(MemberOfAttribute, ObjectClass),
		)
	}

	// Bind before query
	serviceAccountUsername := ldap.GetUserExternalID(config.ServiceAccountUsername, config.DefaultLoginDomain)
	err := lConn.Bind(serviceAccountUsername, config.ServiceAccountPassword)
	if err != nil {
		return nil, fmt.Errorf("activedirectory: error binding service account: %w", err)
	}

	results, err := lConn.SearchWithPaging(search, 1000)
	if err != nil {
		ldapErr, ok := reflect.ValueOf(err).Interface().(*ldapv3.Error)
		if ok && ldapErr.ResultCode != ldapv3.LDAPResultNoSuchObject {
			return []v3.Principal{}, fmt.Errorf("activedirectory: error searching for query %s: %w", query, err)
		}
	}

	for i := 0; i < len(results.Entries); i++ {
		entry := results.Entries[i]
		identifierAttr := p.identifierAttributeForScope(config, scope)
		principal, err := ldap.AttributesToPrincipal(entry.Attributes, results.Entries[i].DN, scope, ProviderName, config.UserObjectClass, config.UserNameAttribute, config.UserLoginAttribute, config.GroupObjectClass, config.GroupNameAttribute, identifierAttr)
		if err != nil {
			logrus.Errorf("Error translating search result: %s", err)
			continue
		}
		principals = append(principals, *principal)
	}

	return principals, nil
}

func (p *adProvider) ldapConnection(config *v3.ActiveDirectoryConfig, caPool *x509.CertPool) (*ldapv3.Conn, error) {
	servers := config.Servers
	TLS := config.TLS
	port := config.Port
	connectionTimeout := config.ConnectionTimeout
	startTLS := config.StartTLS
	return ldap.NewLDAPConn(servers, TLS, startTLS, port, connectionTimeout, caPool)
}
func (p *adProvider) permissionCheck(attributes []*ldapv3.EntryAttribute, config *v3.ActiveDirectoryConfig) bool {
	userObjectClass := config.UserObjectClass
	userEnabledAttribute := config.UserEnabledAttribute
	userDisabledBitMask := config.UserDisabledBitMask
	return ldap.HasPermission(attributes, userObjectClass, userEnabledAttribute, userDisabledBitMask)
}
