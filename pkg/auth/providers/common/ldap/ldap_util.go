package ldap

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	ldapv3 "github.com/go-ldap/ldap/v3"
	"github.com/pkg/errors"
	"github.com/rancher/apiserver/pkg/apierror"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/norman/httperror"
	"github.com/rancher/wrangler/v3/pkg/schemas/validation"
	"github.com/sirupsen/logrus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ErrIdentifierAttributeMissing is returned by AttributesToPrincipal when the entry has no value for
// the configured user or group ID attribute.
var ErrIdentifierAttributeMissing = errors.New("identifier attribute not found")

type ConfigAttributes struct {
	GroupMemberMappingAttribute string
	GroupNameAttribute          string
	GroupObjectClass            string
	GroupSearchAttribute        string
	ObjectClass                 string
	ProviderName                string
	UserLoginAttribute          string
	UserNameAttribute           string
	UserObjectClass             string
	UserIDAttribute             string
	GroupIDAttribute            string
}

func Connect(config *v3.LdapConfig, caPool *x509.CertPool) (*ldapv3.Conn, error) {
	return NewLDAPConn(config.Servers, config.TLS, config.StartTLS, config.Port, config.ConnectionTimeout, caPool)
}

func NewLDAPConn(servers []string, TLS, startTLS bool, port int64, connectionTimeout int64, caPool *x509.CertPool) (*ldapv3.Conn, error) {
	logrus.Debug("Now creating Ldap connection")
	var (
		lConn     *ldapv3.Conn
		err       error
		tlsConfig *tls.Config
	)
	ldapv3.DefaultTimeout = time.Duration(connectionTimeout) * time.Millisecond

	if len(servers) < 1 {
		return nil, errors.New("ldap: invalid server config. at least 1 server needs to be configured")
	}

	for _, server := range servers {
		tlsConfig = &tls.Config{RootCAs: caPool, InsecureSkipVerify: false, ServerName: server}
		if TLS {
			lConn, err = ldapv3.DialTLS("tcp", fmt.Sprintf("%s:%d", server, port), tlsConfig)
			if err != nil {
				err = fmt.Errorf("ldap: error creating ssl connection: %w", err)
			}
		} else if startTLS {
			lConn, err = ldapv3.Dial("tcp", fmt.Sprintf("%s:%d", server, port))
			if err != nil {
				err = fmt.Errorf("ldap: error creating connection for startTLS: %w", err)
			} else if err = lConn.StartTLS(tlsConfig); err != nil {
				err = fmt.Errorf("ldap: error upgrading startTLS connection: %w", err)
			}
		} else {
			lConn, err = ldapv3.Dial("tcp", fmt.Sprintf("%s:%d", server, port))
			if err != nil {
				err = fmt.Errorf("ldap: error creating connection: %w", err)
			}
		}
		if err == nil {
			lConn.SetTimeout(time.Duration(connectionTimeout) * time.Millisecond)
			return lConn, nil
		}
	}

	return nil, err
}

func GetUserExternalID(username string, loginDomain string) string {
	if strings.Contains(username, "\\") {
		return username
	}
	if loginDomain != "" {
		return loginDomain + "\\" + username
	}

	return username
}

func HasPermission(attributes []*ldapv3.EntryAttribute, userObjectClass string, userEnabledAttribute string, userDisabledBitMask int64) bool {
	var permission int64
	if !IsType(attributes, userObjectClass) {
		return true
	}

	if userEnabledAttribute != "" {
		for _, attr := range attributes {
			if attr.Name == userEnabledAttribute {
				if len(attr.Values) > 0 && attr.Values[0] != "" {
					intAttr, err := strconv.ParseInt(attr.Values[0], 10, 64)
					if err != nil {
						logrus.Errorf("Failed to get USER_ENABLED_ATTRIBUTE, error: %v", err)
						return false
					}
					permission = intAttr
				}
			}
		}
	} else {
		return true
	}
	permission = permission & userDisabledBitMask
	return permission != userDisabledBitMask
}

func IsType(search []*ldapv3.EntryAttribute, varType string) bool {
	for _, attrib := range search {
		if strings.EqualFold(attrib.Name, "objectClass") {
			for _, val := range attrib.Values {
				if strings.EqualFold(val, varType) {
					logrus.Debugf("ldap IsType found object of type %s", varType)
					return true
				}
			}
		}
	}
	logrus.Debugf("ldap IsType failed to determine if object is type: %s", varType)
	return false
}

func GetAttributeValuesByName(search []*ldapv3.EntryAttribute, attributeName string) []string {
	for _, attrib := range search {
		if attrib.Name == attributeName {
			return attrib.Values
		}
	}
	return []string{}
}

func AuthenticateServiceAccountUser(serviceAccountPassword, serviceAccountUsername, defaultLoginDomain string, lConn ldapv3.Client) error {
	logrus.Debug("Binding service account username password")
	if serviceAccountPassword == "" {
		return apierror.NewAPIError(validation.MissingRequired, "service account password not provided")
	}
	sausername := GetUserExternalID(serviceAccountUsername, defaultLoginDomain)

	err := lConn.Bind(sausername, serviceAccountPassword)
	if err != nil {
		if ldapv3.IsErrorWithCode(err, ldapv3.LDAPResultInvalidCredentials) {
			return apierror.WrapAPIError(err, validation.Unauthorized, "authentication failed")
		}
		return apierror.WrapAPIError(err, validation.ServerError, "server error while authenticating")
	}

	return nil
}

func AttributesToPrincipal(attribs []*ldapv3.EntryAttribute, dnStr, scope, providerName, userObjectClass, userNameAttribute, userLoginAttribute, groupObjectClass, groupNameAttribute, identifierAttribute string) (*v3.Principal, error) {
	var accountName, login, kind string
	externalID := dnStr
	externalIDType := scope

	if identifierAttribute != "" {
		values := GetAttributeValuesByName(attribs, identifierAttribute)
		if len(values) == 0 || values[0] == "" {
			return nil, fmt.Errorf("ldap: %w: %q on entry %s", ErrIdentifierAttributeMissing, identifierAttribute, dnStr)
		}
		externalID = values[0]
	}

	if IsType(attribs, userObjectClass) {
		for _, attr := range attribs {
			if attr.Name == userNameAttribute {
				if len(attr.Values) != 0 {
					accountName = attr.Values[0]
				} else {
					accountName = externalID
				}
			}
			if attr.Name == userLoginAttribute {
				if len(attr.Values) > 0 && attr.Values[0] != "" {
					login = attr.Values[0]
				}
			}
		}
		if login == "" {
			login = accountName
		}
		kind = "user"
	} else if IsType(attribs, groupObjectClass) {
		for _, attr := range attribs {
			if attr.Name == groupNameAttribute {
				if len(attr.Values) != 0 {
					accountName = attr.Values[0]
				} else {
					accountName = externalID
				}
			}
			if attr.Name == userLoginAttribute {
				if len(attr.Values) > 0 && attr.Values[0] != "" {
					login = attr.Values[0]
				}
			}
		}
		if login == "" {
			login = accountName
		}
		kind = "group"
	} else {
		return nil, fmt.Errorf("ldap: error getting attributes for %s", dnStr)
	}

	principal := &v3.Principal{
		ObjectMeta:    metav1.ObjectMeta{Name: externalIDType + "://" + externalID},
		DisplayName:   accountName,
		LoginName:     login,
		PrincipalType: kind,
		Me:            true,
		Provider:      providerName,
	}
	return principal, nil
}

func GatherParentGroups(groupPrincipal v3.Principal, searchDomain string, groupScope string, config *ConfigAttributes, lConn ldapv3.Client,
	groupMap map[string]bool, nestedGroupPrincipals *[]v3.Principal, searchAttributes []string) error {
	parts := strings.SplitN(groupPrincipal.ObjectMeta.Name, ":", 2)
	if len(parts) != 2 {
		return errors.Errorf("invalid id %v", groupPrincipal.ObjectMeta.Name)
	}
	groupDN := strings.TrimPrefix(parts[1], "//")

	if config.GroupIDAttribute != "" {
		dn, err := ResolveIdentifierToDN(searchDomain, config.GroupObjectClass, config.GroupIDAttribute, groupDN, lConn)
		if err != nil {
			return fmt.Errorf("ldap: failed to resolve group identifier %q to DN: %w", groupDN, err)
		}
		groupDN = dn
		searchAttributes = append(slices.Clone(searchAttributes), config.GroupIDAttribute)
	}

	return gatherParentGroupsByDN(groupPrincipal.ObjectMeta.Name, groupDN, searchDomain, groupScope, config, lConn, groupMap, nestedGroupPrincipals, searchAttributes)
}

func gatherParentGroupsByDN(groupName, groupDN, searchDomain, groupScope string, config *ConfigAttributes, lConn ldapv3.Client,
	groupMap map[string]bool, nestedGroupPrincipals *[]v3.Principal, searchAttributes []string) error {
	groupMap[groupName] = true

	filter := fmt.Sprintf(
		"(&(%s=%s)(%s=%s))",
		SanitizeAttr(config.GroupMemberMappingAttribute),
		ldapv3.EscapeFilter(groupDN),
		config.ObjectClass,
		SanitizeAttr(config.GroupObjectClass),
	)

	searchGroup := NewWholeSubtreeSearchRequest(
		searchDomain,
		filter,
		searchAttributes,
	)

	resultGroups, err := lConn.SearchWithPaging(searchGroup, 1000)
	if err != nil {
		return err
	}

	type parentGroup struct {
		principal v3.Principal
		dn        string
	}
	var parents []parentGroup
	for _, entry := range resultGroups.Entries {
		principal, err := AttributesToPrincipal(entry.Attributes, entry.DN, groupScope, config.ProviderName, config.UserObjectClass, config.UserNameAttribute, config.UserLoginAttribute, config.GroupObjectClass, config.GroupNameAttribute, config.GroupIDAttribute)
		if err != nil {
			logrus.Errorf("Error translating group result: %v", err)
			continue
		}
		parents = append(parents, parentGroup{principal: *principal, dn: entry.DN})
	}

	for _, parent := range parents {
		if _, ok := groupMap[parent.principal.ObjectMeta.Name]; ok {
			continue
		}

		*nestedGroupPrincipals = append(*nestedGroupPrincipals, parent.principal)
		err = gatherParentGroupsByDN(parent.principal.ObjectMeta.Name, parent.dn, searchDomain, groupScope, config, lConn, groupMap, nestedGroupPrincipals, searchAttributes)
		if err != nil {
			return err
		}
	}

	return nil
}

// NewIdentifierSearchRequest builds a whole-subtree search for the single entry of the given
// object class whose identifier attribute equals identifierValue.
func NewIdentifierSearchRequest(searchBase, objectClass, identifierAttribute, identifierValue string, attributes []string) *ldapv3.SearchRequest {
	filter := fmt.Sprintf(
		"(&(%s=%s)(%s=%s))",
		"objectClass",
		SanitizeAttr(objectClass),
		SanitizeAttr(identifierAttribute),
		ldapv3.EscapeFilter(identifierValue),
	)
	return NewWholeSubtreeSearchRequest(searchBase, filter, attributes)
}

// ResolveIdentifierToDN returns the DN of the single entry whose identifier attribute equals identifierValue.
func ResolveIdentifierToDN(searchBase, objectClass, identifierAttribute, identifierValue string, lConn ldapv3.Client) (string, error) {
	search := NewIdentifierSearchRequest(searchBase, objectClass, identifierAttribute, identifierValue, []string{"dn"})
	result, err := lConn.Search(search)
	if err != nil {
		return "", fmt.Errorf("ldap: error resolving identifier %s=%s: %w", identifierAttribute, identifierValue, err)
	}

	if len(result.Entries) == 0 {
		return "", fmt.Errorf("ldap: no entry found for %s=%s", identifierAttribute, identifierValue)
	}
	if len(result.Entries) > 1 {
		return "", fmt.Errorf("ldap: multiple entries found for %s=%s, expected unique identifier", identifierAttribute, identifierValue)
	}

	return result.Entries[0].DN, nil
}

func FindNonDuplicateBetweenGroupPrincipals(newGroupPrincipals []v3.Principal, groupPrincipals []v3.Principal, nonDupGroupPrincipals []v3.Principal) []v3.Principal {
	for _, gp := range newGroupPrincipals {
		counter := 0
		for _, usermembergp := range groupPrincipals {
			// check the groups ObjectMeta.Name and name fields value are the same, then they are the same group
			if gp.ObjectMeta.Name == usermembergp.ObjectMeta.Name && gp.DisplayName == usermembergp.DisplayName {
				break
			}

			counter++
		}
		if counter == len(groupPrincipals) {
			nonDupGroupPrincipals = append(nonDupGroupPrincipals, gp)
		}
	}

	return nonDupGroupPrincipals
}

func NewCAPool(cert string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, err
	}
	pool.AppendCertsFromPEM([]byte(cert))
	return pool, nil
}

// NewWholeSubtreeSearchRequest will return a NewDefaultSearchRequest with a ScopeWholeSubtree scope
func NewWholeSubtreeSearchRequest(baseDN, filter string, attributes []string) *ldapv3.SearchRequest {
	return NewDefaultSearchRequest(baseDN, filter, ldapv3.ScopeWholeSubtree, attributes)
}

// NewBaseObjectSearchRequest will return a NewDefaultSearchRequest with a ScopeBaseObject scope
func NewBaseObjectSearchRequest(baseDN, filter string, attributes []string) *ldapv3.SearchRequest {
	return NewDefaultSearchRequest(baseDN, filter, ldapv3.ScopeBaseObject, attributes)
}

// NewDefaultSearchRequest will return a new *ldapv3.SearchRequest based on some fixed common arguments:
// - DerefAliases (NeverDerefAliases)
// - SizeLimit (0)
// - TimeLimit (0)
// - TypesOnly (false)
// - Controls (nil)
func NewDefaultSearchRequest(baseDN, filter string, scope int, attributes []string) *ldapv3.SearchRequest {
	return ldapv3.NewSearchRequest(
		baseDN,                   // BaseDN
		scope,                    // Scope
		ldapv3.NeverDerefAliases, // DerefAliases
		0,                        // SizeLimit
		0,                        // TimeLimit
		false,                    // TypesOnly
		filter,                   // Filter
		attributes,               // Attributes
		nil,                      // Controls
	)
}

// According to RFC4512 https://datatracker.ietf.org/doc/html/rfc4512#section-1.4
// Object identifiers (OIDs) [X.680] are represented in LDAP using a
// dot-decimal format conforming to the ABNF:
//
//	numericoid = number 1*( DOT number )
//
// Short names, also known as descriptors, are used as more readable
// aliases for object identifiers.  Short names are case insensitive and
// conform to the ABNF:
//
//	descr = keystring
//
// Where either an object identifier or a short name may be specified,
// the following production is used:
//
//	oid = descr / numericoid
//
// Where
//
//	descr = keystring
//	keystring = leadkeychar *keychar
//	leadkeychar = ALPHA
//	keychar = ALPHA / DIGIT / HYPHEN
//	number  = DIGIT / ( LDIGIT 1*DIGIT )
//
//	ALPHA   = %x41-5A / %x61-7A   ; "A"-"Z" / "a"-"z"
//	DIGIT   = %x30 / LDIGIT       ; "0"-"9"
//	LDIGIT  = %x31-39             ; "1"-"9"
//	HYPHEN  = %x2D ; hyphen ("-")
//	DOT     = %x2E ; period (".")
var (
	invalidIdentifierChars = regexp.MustCompile(`[^a-zA-Z0-9\-.]`)
	shortNameRegex         = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9\-]*$`)
	oidRegex               = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*))*$`)
)

// SanitizeAttr removes all invalid characters from the LDAP attribute name
// regardless of whether it produces a valid LDAP identifier or not.
// The main purpose is to prevent LDAP injections.
func SanitizeAttr(attr string) string {
	return invalidIdentifierChars.ReplaceAllString(attr, "")
}

// IsValidAttr returns true if the given attribute name conforms with
// either numeric OID or short name format.
func IsValidAttr(attr string) bool {
	if shortNameRegex.MatchString(attr) {
		return true
	}
	if oidRegex.MatchString(attr) {
		return true
	}
	return false
}

// IdentifierAttributeConfigError returns a 422 error that names userIDAttribute when err is a login
// error whose cause is ErrIdentifierAttributeMissing. It returns any other error unchanged. The
// provider setup actions need it: the norman API handler that serves them reports an
// apierror.APIError from their test login as a 500.
func IdentifierAttributeConfigError(err error) error {
	var apiErr *apierror.APIError
	if errors.As(err, &apiErr) && errors.Is(apiErr.Cause, ErrIdentifierAttributeMissing) {
		return httperror.NewAPIError(httperror.InvalidBodyContent, fmt.Sprintf("invalid userIDAttribute: %v", apiErr.Cause))
	}
	return err
}
