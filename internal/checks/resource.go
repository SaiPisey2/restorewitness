package checks

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/SaiPisey2/restorewitness/internal/config"
)

func runResourceExists(ctx context.Context, env Env, r *config.ResourceExists) Result {
	ns, err := env.sandboxNS(r.Namespace)
	if err != nil {
		return errResult("%v", err)
	}
	gv, err := schema.ParseGroupVersion(r.APIVersion)
	if err != nil {
		return errResult("apiVersion %q: %v", r.APIVersion, err)
	}
	m, err := env.Mapper.RESTMapping(schema.GroupKind{Group: gv.Group, Kind: r.Kind}, gv.Version)
	if err != nil {
		return errResult("resolve %s %s: %v", r.APIVersion, r.Kind, err)
	}
	if m.Scope.Name() != meta.RESTScopeNameNamespace {
		return errResult("%s %s is not namespaced", r.APIVersion, r.Kind)
	}
	if _, err := env.Dynamic.Resource(m.Resource).Namespace(ns).Get(ctx, r.Name, metav1.GetOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			return Result{Status: StatusFail, Message: fmt.Sprintf("%s %s not found", r.Kind, r.Name)}
		}
		return errResult("get %s %s: %v", r.Kind, r.Name, err)
	}
	return Result{Status: StatusPass, Message: fmt.Sprintf("%s %s exists", r.Kind, r.Name)}
}
