package cfndiff

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// renderIntrinsics turns the CloudFormation intrinsics in v into text a person can read, as upstream's renderIntrinsics does, for the IAM and security-group extraction, its only user.
//
// A {"Ref": id} becomes "${id}", a {"Fn::GetAtt": [id, attr]} becomes "${id.attr}", a Fn::Join over a literal list is evaluated, a {"Ref": "AWS::NoValue"} is dropped from lists and objects, and any other intrinsic is written as JSON.stringify writes it, its arguments rendered.
// It reports false where upstream returns undefined: when v is {"Ref": "AWS::NoValue"}.
// It returns an error where upstream throws a TypeError, when Fn::GetAtt's or Fn::Join's arguments are null (J.4-D10).
func renderIntrinsics(v any) (any, bool, error) {
	if isNoValue(v) {
		return nil, false, nil
	}
	switch v := v.(type) {
	case []any:
		r, err := renderList(v)
		return r, true, err
	case *Object:
		if fn, args, ok := intrinsic(v); ok {
			s, err := renderIntrinsic(fn, args)
			return s, true, err
		}
		r := &Object{}
		for _, k := range v.Keys() {
			e, _ := v.Get(k)
			if isNoValue(e) {
				continue
			}
			re, _, err := renderIntrinsics(e)
			if err != nil {
				return nil, false, err
			}
			r.Set(k, re)
		}
		return r, true, nil
	}
	return v, true, nil
}

// renderList renders a list's elements, dropping each {"Ref": "AWS::NoValue"}.
func renderList(l []any) ([]any, error) {
	r := []any{}
	for _, e := range l {
		if isNoValue(e) {
			continue
		}
		re, _, err := renderIntrinsics(e)
		if err != nil {
			return nil, err
		}
		r = append(r, re)
	}
	return r, nil
}

// renderIntrinsic renders one intrinsic function, as upstream's renderIntrinsics does once getIntrinsic has found it.
// Ref and Fn::GetAtt write their arguments as JavaScript concatenates them, unrendered, so a non-string reads as String writes it and a missing element of Fn::GetAtt's as "undefined".
func renderIntrinsic(fn string, args any) (string, error) {
	switch fn {
	case "Ref":
		return "${" + cfntemplate.ToString(args) + "}", nil
	case "Fn::GetAtt":
		id, hasID, err := jsIndex(args, 0)
		if err != nil {
			return "", err
		}
		attr, hasAttr, err := jsIndex(args, 1)
		if err != nil {
			return "", err
		}
		return "${" + concatString(id, hasID) + "." + concatString(attr, hasAttr) + "}", nil
	case "Fn::Join":
		separator, hasSeparator, err := jsIndex(args, 0)
		if err != nil {
			return "", err
		}
		list, hasList, err := jsIndex(args, 1)
		if err != nil {
			return "", err
		}
		return unFnJoin(separator, hasSeparator, list, hasList)
	}
	r, has, err := renderIntrinsics(args)
	if err != nil {
		return "", err
	}
	return stringifyIntrinsic(fn, r, has), nil
}

// unFnJoin evaluates Fn::Join when its list is a literal list, as upstream's unCloudFormationFnJoin does: a missing separator joins with ",", as JavaScript's join does, and a null element is written as nothing.
// Otherwise it writes the intrinsic as JSON, its missing arguments as null.
func unFnJoin(separator any, hasSeparator bool, list any, hasList bool) (string, error) {
	if l, ok := list.([]any); ok {
		r, err := renderList(l)
		if err != nil {
			return "", err
		}
		sep := ","
		if hasSeparator {
			sep = cfntemplate.ToString(separator)
		}
		s := make([]string, len(r))
		for i, e := range r {
			if e != nil {
				s[i] = cfntemplate.ToString(e)
			}
		}
		return strings.Join(s, sep), nil
	}
	// A missing argument is undefined, which renderIntrinsics keeps and JSON.stringify writes in a list as null.
	r, err := renderList([]any{separator, list})
	if err != nil {
		return "", err
	}
	return stringifyIntrinsic("Fn::Join", r, true), nil
}

// stringifyIntrinsic writes {fn: args} as JSON.stringify does; when args is missing, the member is left out, as JSON.stringify leaves out undefined.
func stringifyIntrinsic(fn string, args any, has bool) string {
	o := &Object{}
	if has {
		o.Set(fn, args)
	}
	// A rendered template value always formats.
	b, _ := cfntemplate.FormatJSON(o, "")
	return string(b)
}

// concatString returns v as JavaScript's + writes it into a string: a missing value as "undefined", and anything else as String writes it.
func concatString(v any, has bool) string {
	if !has {
		return "undefined"
	}
	return cfntemplate.ToString(v)
}

// intrinsic reports whether o is an intrinsic function, a one-member object whose key is Ref or starts with "Fn::", as upstream's getIntrinsic does, and returns its name and arguments.
func intrinsic(o *Object) (fn string, args any, ok bool) {
	if o.Len() != 1 {
		return "", nil, false
	}
	k := o.Keys()[0]
	if k != "Ref" && !strings.HasPrefix(k, "Fn::") {
		return "", nil, false
	}
	args, _ = o.Get(k)
	return k, args, true
}

// isNoValue reports whether v is {"Ref": "AWS::NoValue"}.
func isNoValue(v any) bool {
	o, ok := v.(*Object)
	if !ok || o == nil {
		return false
	}
	fn, args, ok := intrinsic(o)
	return ok && fn == "Ref" && args == "AWS::NoValue"
}

// jsIndex returns v[i] as JavaScript reads it, and whether it is defined: a list's element, a string's UTF-16 code unit as a string, or an object's member named i.
// Reading from null throws a TypeError in JavaScript, which jsIndex returns as an error (J.4-D10).
func jsIndex(v any, i int) (any, bool, error) {
	switch v := v.(type) {
	case nil:
		return nil, false, typeError("Cannot read properties of null (reading '%d')", i)
	case []any:
		if i < len(v) {
			return v[i], true, nil
		}
	case string:
		if u := utf16.Encode([]rune(v)); i < len(u) {
			return string(utf16.Decode(u[i : i+1])), true, nil
		}
	case *Object:
		e, ok := v.Get(strconv.Itoa(i))
		return e, ok, nil
	}
	return nil, false, nil
}

// typeError returns the error the extraction of IAM and security-group changes returns where upstream's throws a TypeError, failing upstream's whole diff.
//
// J.4-D10: this mirrors upstream pending review.
// Upstream's extraction reads members of null, calls list methods on values that aren't lists and uses the in operator on numbers, each of which throws, so the diff of a template holding such a value fails; [DiffTemplate] and [FullDiff] return the error in its place, with no diff.
// The proposed fix reads such a value as Go naturally does, as holding nothing, so that the diff succeeds; approving it replaces each call of typeError with that reading.
func typeError(format string, args ...any) error {
	return fmt.Errorf("TypeError: "+format, args...)
}
