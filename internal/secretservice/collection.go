//go:build linux

package secretservice

import (
	"context"
	"errors"
	"fmt"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
	"github.com/gopasspw/gopass/pkg/debug"
)

// Collection implements org.freedesktop.Secret.Collection.
type Collection struct {
	svc   *Service
	store Store
	name  string
	path  dbus.ObjectPath

	props *prop.Properties
}

// ensureCollection returns the exported collection object at its canonical
// path, creating and exporting it on first use.
func (s *Service) ensureCollection(ctx context.Context, name string) (*Collection, error) {
	return s.ensureCollectionFor(ctx, name, s.store)
}

// ensureCollectionFor returns the exported collection object for a specific
// backend, creating and exporting it on first use. It is used for the volatile
// session collection, which is not served by the gopass store.
func (s *Service) ensureCollectionFor(ctx context.Context, name string, store Store) (*Collection, error) {
	return s.ensureCollectionForPath(ctx, name, store, CollectionDBusPath(name))
}

// ensureCollectionForPath exports a collection object at an explicit object
// path. The same collection can be exported at several paths: its canonical
// path plus one per alias.
func (s *Service) ensureCollectionForPath(ctx context.Context, name string, store Store, p dbus.ObjectPath) (*Collection, error) {
	unlock := s.lockPath(p)
	defer unlock()

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()

		return nil, fmt.Errorf("service is stopped")
	}
	if existing, ok := s.collections[string(p)]; ok {
		s.mu.Unlock()
		if existing.store != store || existing.name != name {
			return nil, fmt.Errorf("collection path %s already bound to %s", p, existing.name)
		}

		return existing, nil
	}
	s.mu.Unlock()

	c := &Collection{
		svc:   s,
		store: store,
		name:  name,
		path:  p,
	}

	if err := s.dbusExport(c, c.path, CollectionIface); err != nil {
		return nil, fmt.Errorf("export collection %s at %s: %w", name, p, err)
	}

	if err := s.dbusExport(introspectable(collectionIntrospection), c.path, IntrospectableIface); err != nil {
		_ = s.dbusExport(nil, c.path, CollectionIface)

		return nil, fmt.Errorf("export collection introspection %s: %w", name, err)
	}

	if err := c.exportProps(ctx); err != nil {
		_ = s.dbusExport(nil, c.path, CollectionIface)
		_ = s.dbusExport(nil, c.path, IntrospectableIface)

		return nil, err
	}

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		_ = s.dbusExport(nil, c.path, CollectionIface)
		_ = s.dbusExport(nil, c.path, PropertiesIface)
		_ = s.dbusExport(nil, c.path, IntrospectableIface)

		return nil, fmt.Errorf("service is stopped")
	}
	s.collections[string(c.path)] = c
	s.mu.Unlock()

	return c, nil
}

// collection returns the canonical object of an already-exported collection.
func (s *Service) collection(name string) (*Collection, bool) {
	return s.collectionAt(CollectionDBusPath(name))
}

// exportProps loads the collection's data and exports its D-Bus properties.
func (c *Collection) exportProps(ctx context.Context) error {
	data, err := c.store.GetCollection(ctx, c.name)
	if err != nil {
		return err
	}

	items, err := c.itemPaths(ctx)
	if err != nil {
		return err
	}

	props, err := c.svc.dbusExportProps(c.path, prop.Map{
		CollectionIface: {
			"Items":    {Value: items, Writable: false, Emit: prop.EmitTrue},
			"Label":    {Value: data.Label, Writable: true, Emit: prop.EmitInvalidates, Callback: c.setLabel},
			"Locked":   {Value: data.Locked, Writable: false, Emit: prop.EmitTrue},
			"Created":  {Value: unixOrZero(data.Created), Writable: false, Emit: prop.EmitConst},
			"Modified": {Value: unixOrZero(data.Modified), Writable: false, Emit: prop.EmitTrue},
		},
	})
	if err != nil {
		return fmt.Errorf("export collection properties: %w", err)
	}
	c.props = props

	return nil
}

// itemPaths returns the object paths of the collection's items. Every item is
// exported before its path is published, so a client that enumerates Items and
// then calls GetSecret directly does not receive UnknownObject.
func (c *Collection) itemPaths(ctx context.Context) ([]dbus.ObjectPath, error) {
	ids, err := c.store.Items(ctx, c.name)
	if err != nil {
		return nil, err
	}

	paths := make([]dbus.ObjectPath, 0, len(ids))
	for _, id := range ids {
		item, err := c.svc.ensureItem(ctx, c.name, id)
		if err != nil {
			debug.Log("secret-service: cannot export item %s/%s: %s", c.name, id, err)

			continue
		}
		paths = append(paths, item.path)
	}

	return paths, nil
}

// refreshItems recomputes and publishes the Items property on every exported
// object of the collection.
func (c *Collection) refreshItems(ctx context.Context) {
	paths, err := c.itemPaths(ctx)
	if err != nil {
		return
	}

	for _, o := range c.svc.collectionObjects(c.name) {
		if o.props == nil {
			continue
		}
		o.props.SetMust(CollectionIface, "Items", paths)
	}
}

// setLabel persists a label change made via the Properties interface. The prop
// package updates its own value after this returns; it must not be called
// re-entrantly.
func (c *Collection) setLabel(ch *prop.Change) *dbus.Error {
	ctx := context.Background()

	data, err := c.store.GetCollection(ctx, c.name)
	if err != nil {
		return errNotFound(err)
	}
	if data.Locked {
		return errLocked(fmt.Errorf("collection is locked: %s", c.name))
	}

	label, _ := ch.Value.(string)
	if err := c.store.SetCollectionLabel(ctx, c.name, label); err != nil {
		return collectionError(err)
	}

	// The callback runs while the prop package holds c.props' lock. Syncing
	// the other exported objects (aliases) and refreshing Modified must not run
	// here: SetMust on another object's props would block on that object's
	// lock, so two concurrent label writes through different objects could
	// deadlock. Defer the cross-object work until after the callback returns.
	c.svc.goAsync(func(ctx context.Context) {
		c.syncLabel(ctx)
	})

	return nil
}

// syncLabel propagates a persisted label change to every exported object of
// the collection and republishes the Modified timestamp. It runs on its own
// tracked goroutine because the prop callback that triggers it holds the
// originating object's property lock.
func (c *Collection) syncLabel(ctx context.Context) {
	if ctx.Err() != nil || c.svc.isStopped() {
		return
	}

	// Reload the final stored label so racing writes cannot publish a stale
	// value.
	data, err := c.store.GetCollection(ctx, c.name)
	if err != nil || data.Locked || ctx.Err() != nil || c.svc.isStopped() {
		return
	}

	for _, o := range c.svc.collectionObjects(c.name) {
		if o.props == nil {
			continue
		}
		setPropIfChanged(o.props, CollectionIface, "Label", data.Label)
		setPropIfChanged(o.props, CollectionIface, "Modified", unixOrZero(data.Modified))
	}

	// Announce the change at the service level as well, so clients listening
	// for Service.CollectionChanged observe label updates.
	c.svc.serviceChanged(c.name)
}

// Delete implements org.freedesktop.Secret.Collection.Delete.
func (c *Collection) Delete() (dbus.ObjectPath, *dbus.Error) {
	ctx := context.Background()

	// The volatile session collection cannot be deleted; it disappears with
	// the daemon.
	if c.name == SessionCollectionName {
		return NullPath, errUnsupported(fmt.Errorf("the session collection cannot be deleted"))
	}

	data, err := c.store.GetCollection(ctx, c.name)
	if err != nil {
		return NullPath, errNotFound(err)
	}
	if data.Locked {
		return NullPath, errLocked(fmt.Errorf("collection is locked: %s", c.name))
	}

	if err := c.store.DeleteCollection(ctx, c.name); err != nil {
		if errors.Is(err, errCollectionLocked) {
			return NullPath, errLocked(err)
		}

		return NullPath, errNotFound(err)
	}

	// Drop aliases that pointed at the deleted collection.
	if err := c.svc.removeAliasesFor(ctx, c.name); err != nil {
		debug.Log("secret-service: removing aliases for %s: %s", c.name, err)
	}

	// Collect exported items and collection objects, then unexport each under
	// its per-path lock so concurrent ensureItem/ensureCollectionForPath calls
	// cannot race and resurrect deleted objects.
	c.svc.mu.Lock()
	var items []*Item
	for _, item := range c.svc.items {
		if item.collection == c.name {
			items = append(items, item)
		}
	}
	c.svc.mu.Unlock()

	for _, item := range items {
		unlock := c.svc.lockPath(item.path)
		c.svc.mu.Lock()
		delete(c.svc.items, itemKey(item.collection, item.id))
		c.svc.mu.Unlock()
		if c.svc.conn != nil {
			_ = c.svc.dbusExport(nil, item.path, ItemIface)
			_ = c.svc.dbusExport(nil, item.path, PropertiesIface)
			_ = c.svc.dbusExport(nil, item.path, IntrospectableIface)
		}
		unlock()
	}

	objects := c.svc.collectionObjects(c.name)
	for _, o := range objects {
		c.svc.unexportCollection(o)
		c.svc.emitServiceSignal(ServiceIface+".CollectionDeleted", o.path)
	}

	_ = c.svc.refreshCollectionsProperty(ctx)

	return NullPath, nil
}

// SearchItems implements org.freedesktop.Secret.Collection.SearchItems.
func (c *Collection) SearchItems(attributes map[string]string) ([]dbus.ObjectPath, *dbus.Error) {
	ctx := context.Background()

	data, err := c.store.GetCollection(ctx, c.name)
	if err != nil {
		return nil, errNotFound(err)
	}
	if data.Locked {
		return []dbus.ObjectPath{}, nil
	}

	items, err := c.store.SearchItems(ctx, c.name, attributes)
	if err != nil {
		return nil, errNotFound(err)
	}

	paths := make([]dbus.ObjectPath, 0, len(items))
	for _, it := range items {
		if _, err := c.svc.ensureItem(ctx, c.name, it.ID); err != nil {
			continue
		}
		paths = append(paths, ItemDBusPath(c.name, it.ID))
	}

	return paths, nil
}

// CreateItem implements org.freedesktop.Secret.Collection.CreateItem.
//
// When replace is true and an existing item has exactly the same attributes as
// the new one, that item is overwritten atomically instead of creating a
// duplicate. This matches libsecret's ReplaceItems behaviour.
func (c *Collection) CreateItem(properties map[string]dbus.Variant, secret Secret, replace bool, sender dbus.Sender) (dbus.ObjectPath, dbus.ObjectPath, *dbus.Error) {
	ctx := context.Background()

	data, err := c.store.GetCollection(ctx, c.name)
	if err != nil {
		return NullPath, NullPath, errNotFound(err)
	}
	if data.Locked {
		return NullPath, NullPath, errLocked(fmt.Errorf("collection is locked: %s", c.name))
	}

	value, err := c.svc.decryptSecret(secret, sender)
	if err != nil {
		return NullPath, NullPath, secretError(err)
	}
	defer clear(value)

	item := &ItemData{
		Secret:      value,
		Label:       variantString(properties, ItemIface+".Label"),
		ContentType: secret.ContentType,
		Attributes:  variantAttributes(properties, ItemIface+".Attributes"),
	}
	if item.ContentType == "" {
		item.ContentType = "text/plain"
	}

	id, replaced, err := c.store.CreateOrReplaceItem(ctx, c.name, item, replace)
	if err != nil {
		return NullPath, NullPath, itemError(err)
	}

	exported, err := c.svc.ensureItem(ctx, c.name, id)
	if err != nil {
		return NullPath, NullPath, errUnsupported(err)
	}

	if replaced {
		exported.refreshProps(ctx)
		c.svc.emitCollectionSignal(c.name, CollectionIface+".ItemChanged", exported.path)
	} else {
		c.svc.emitCollectionSignal(c.name, CollectionIface+".ItemCreated", exported.path)
	}

	c.svc.serviceChanged(c.name)
	c.refreshItems(ctx)

	return exported.path, NullPath, nil
}
