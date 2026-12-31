package compose

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"
)

// unreported runs check on a value of each field of a compose type in turn
// and returns the attributes it says nothing about.
func unreported[T any](t *testing.T, check func(T) bool) []string {
	t.Helper()
	var out []string
	typ := reflect.TypeFor[T]()
	for i := range typ.NumField() {
		tag, _, _ := strings.Cut(typ.Field(i).Tag.Get("yaml"), ",")
		if tag == "-" || strings.HasPrefix(tag, "#") {
			continue
		}
		var v T
		if !fill(reflect.ValueOf(&v).Elem().Field(i)) {
			t.Fatalf("cannot make a value for %s", tag)
		}
		if !check(v) {
			out = append(out, tag)
		}
	}
	slices.Sort(out)
	return out
}

// fill sets v to something other than its zero value.
func fill(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Float32:
		v.SetFloat(1)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		key := reflect.New(v.Type().Key()).Elem()
		fill(key)
		v.SetMapIndex(key, reflect.Zero(v.Type().Elem()))
	case reflect.Struct:
		return true
	default:
		return false
	}
	return true
}

// An attribute compose-go learns about must be mapped or reported; adding it
// here is a statement that it is mapped, or covered by a finer check.
func TestEveryAttributeIsHandledOrReported(t *testing.T) {
	same := func(what string, got []string, handled string) {
		t.Helper()
		want := strings.Fields(handled)
		slices.Sort(want)
		for _, a := range got {
			if !slices.Contains(want, a) {
				t.Errorf("%s attribute %q is neither handled nor reported", what, a)
			}
		}
		for _, a := range want {
			if !slices.Contains(got, a) {
				t.Errorf("%s attribute %q is reported, so it does not belong in the handled list", what, a)
			}
		}
	}
	same("service", unreported(t, func(s types.ServiceConfig) bool {
		s.Name = "s"
		r, errBuf := loadRunner(t, "name: t\nservices:\n  s:\n    image: x\n", nil)
		r.warnUnsupported(s)
		return errBuf.Len() > 0
	}), `
		attach build cap_add cap_drop command configs container_name cpu_count
		cpus depends_on deploy develop dns dns_opt dns_search dockerfile
		entrypoint env_file environment expose extends extra_hosts healthcheck
		image init label_file labels links mac_address mem_limit name net
		network_mode networks platform ports post_start pre_stop privileged
		profiles provider pull_policy read_only restart scale secrets shm_size
		stdin_open stop_grace_period stop_signal tmpfs tty ulimits user volumes
		working_dir`)
	same("build", unreported(t, func(b types.BuildConfig) bool { return len(droppedBuildAttributes(&b)) > 0 }), `
		additional_contexts args cache_from cache_to context dockerfile
		dockerfile_inline labels no_cache platforms pull secrets shm_size tags
		target`)
	same("network", unreported(t, func(n types.NetworkConfig) bool { return len(droppedNetworkAttributes(n)) > 0 }), `
		driver external internal ipam labels name`)
}
