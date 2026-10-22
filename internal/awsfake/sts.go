// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake

import (
	"crypto/rand"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The fake models STS's identities, as upstream's FakeSts does, for the toolkit's credential tests: GetCallerIdentity answers for the access key that signed the call, and AssumeRole checks that the caller's account may assume the role and hands out a new access key for the role's account.
// An operation with responses set with On or OnError gets those instead.

// identity is a registered access key's identity.
type identity struct {
	account, arn, userID string
}

type role struct {
	account, name   string
	allowedAccounts []string
}

// AssumedRole is an AssumeRole call the fake answered.
type AssumedRole struct {
	RoleARN           string
	RoleSessionName   string
	ExternalID        string
	SerialNumber      string
	TokenCode         string
	Tags              map[string]string
	TransitiveTagKeys []string
}

// RegisterUser makes accessKey the key of a user in account, in partition, or "aws" when it is empty.
func (f *Server) RegisterUser(account, accessKey, partition string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.registerUser(account, accessKey, partition, fmt.Sprintf("User%d", len(f.identities)+1))
}

func (f *Server) registerUser(account, accessKey, partition, name string) {
	if partition == "" {
		partition = "aws"
	}
	if f.identities == nil {
		f.identities = map[string]identity{}
	}
	f.identities[accessKey] = identity{account: account, arn: fmt.Sprintf("arn:%s:sts::%s:user/%s", partition, account, name), userID: accessKey + ":" + name}
}

// RegisterRole makes roleARN a role in account, which identities in allowedAccounts may assume, or in account itself when there are none.
func (f *Server) RegisterRole(account, roleARN string, allowedAccounts ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(allowedAccounts) == 0 {
		allowedAccounts = []string{account}
	}
	if f.roles == nil {
		f.roles = map[string]role{}
	}
	f.roles[roleARN] = role{account: account, name: fmt.Sprintf("Role%d", len(f.roles)+1), allowedAccounts: allowedAccounts}
}

// FailAssumeRole makes every modelled AssumeRole call fail with code and message, or stops that when code is empty.
func (f *Server) FailAssumeRole(code, message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stsFailure = &stsError{code, message}
	if code == "" {
		f.stsFailure = nil
	}
}

// AssumedRoles returns the AssumeRole calls the fake answered, in order.
func (f *Server) AssumedRoles() []AssumedRole {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.assumed)
}

type stsError struct {
	code, message string
}

var (
	credentialRE = regexp.MustCompile(`Credential=([^/]+)`)
	failRE       = regexp.MustCompile(`<FAIL:([^>]+)>`)
)

// serveSTS answers a GetCallerIdentity or AssumeRole call from the model, and reports false for any other call.
func (f *Server) serveSTS(w http.ResponseWriter, r *http.Request, c Call) bool {
	if c.Op != "GetCallerIdentity" && c.Op != "AssumeRole" {
		return false
	}
	f.mu.Lock()
	body, err := f.sts(r, c)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "text/xml")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `<ErrorResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><Error><Type>Sender</Type><Code>%s</Code><Message>%s</Message></Error><RequestId>1</RequestId></ErrorResponse>`, escape(err.code), escape(err.message))
		return true
	}
	w.WriteHeader(http.StatusOK)
	io.WriteString(w, body)
	return true
}

// sts handles c, with f.mu held.
func (f *Server) sts(r *http.Request, c Call) (string, *stsError) {
	m := credentialRE.FindStringSubmatch(r.Header.Get("Authorization"))
	if m == nil {
		return "", &stsError{"Error", "No correct authorization header"}
	}
	key := m[1]
	if fail := failRE.FindStringSubmatch(key); fail != nil {
		return "", &stsError{fail[1], "STS failing by user request: " + fail[1]}
	}
	id, ok := f.identities[key]
	if !ok {
		return "", &stsError{"Error", "Unrecognized access key used: " + key}
	}
	if c.Op == "GetCallerIdentity" {
		return fmt.Sprintf(`<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult><Arn>%s</Arn><UserId>%s</UserId><Account>%s</Account></GetCallerIdentityResult><ResponseMetadata><RequestId>1</RequestId></ResponseMetadata></GetCallerIdentityResponse>`, escape(id.arn), escape(id.userID), escape(id.account)), nil
	}

	p := c.Params
	roleARN := p.Get("RoleArn")
	if fail := failRE.FindStringSubmatch(roleARN); fail != nil {
		return "", &stsError{fail[1], "STS failing by user request: " + fail[1]}
	}
	if f.stsFailure != nil {
		return "", f.stsFailure
	}
	f.assumed = append(f.assumed, AssumedRole{
		RoleARN:           roleARN,
		RoleSessionName:   p.Get("RoleSessionName"),
		ExternalID:        p.Get("ExternalId"),
		SerialNumber:      p.Get("SerialNumber"),
		TokenCode:         p.Get("TokenCode"),
		Tags:              members(p, "Tags"),
		TransitiveTagKeys: list(p, "TransitiveTagKeys"),
	})
	target, ok := f.roles[roleARN]
	if !ok {
		return "", &stsError{"Error", "No such role: " + roleARN}
	}
	if !slices.Contains(target.allowedAccounts, id.account) {
		return "", &stsError{"Error", fmt.Sprintf("Identity from account: %s not allowed to assume %s, must be one of: %s", id.account, roleARN, strings.Join(target.allowedAccounts, ","))}
	}
	fresh := "ASIA" + strings.ToUpper(rand.Text())
	f.registerUser(target.account, fresh, "", fmt.Sprintf("AssumedRole-%s-%s", target.name, id.userID))
	expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	return fmt.Sprintf(`<AssumeRoleResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleResult><AssumedRoleUser><Arn>%s</Arn><AssumedRoleId>%s:%s</AssumedRoleId></AssumedRoleUser><Credentials><AccessKeyId>%s</AccessKeyId><SecretAccessKey>Secret</SecretAccessKey><SessionToken>Token</SessionToken><Expiration>%s</Expiration></Credentials></AssumeRoleResult><ResponseMetadata><RequestId>1</RequestId></ResponseMetadata></AssumeRoleResponse>`, escape(roleARN), fresh, escape(target.name), fresh, expires), nil
}

// members decodes a query map parameter, such as Tags.member.1.Key and Tags.member.1.Value.
func members(p url.Values, name string) map[string]string {
	var out map[string]string
	for i := 1; p.Has(fmt.Sprintf("%s.member.%d.Key", name, i)); i++ {
		if out == nil {
			out = map[string]string{}
		}
		out[p.Get(fmt.Sprintf("%s.member.%d.Key", name, i))] = p.Get(fmt.Sprintf("%s.member.%d.Value", name, i))
	}
	return out
}

// list decodes a query list parameter, such as TransitiveTagKeys.member.1.
func list(p url.Values, name string) []string {
	var out []string
	for i := 1; p.Has(fmt.Sprintf("%s.member.%d", name, i)); i++ {
		out = append(out, p.Get(fmt.Sprintf("%s.member.%d", name, i)))
	}
	return out
}

func escape(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return b.String()
}
