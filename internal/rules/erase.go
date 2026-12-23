// Erasing a namespace: its rules, their runs and its connections, with the secrets that are kept elsewhere.

package rules

import "context"

// Erase deletes everything the service holds in its scope, history included.
func (r *Rules) Erase(ctx context.Context) error {
	all, err := r.connections(ctx)
	if err != nil {
		return err
	}
	for _, c := range all {
		if !c.Secret {
			continue
		}
		if err := r.o.Secrets.Delete(ctx, r.st.Scope(), c.Name); err != nil {
			return err
		}
	}
	return r.st.Clear(ctx)
}
