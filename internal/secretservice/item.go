//go:build linux

package secretservice

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
	"github.com/gopasspw/gopass/pkg/debug"
)

// unixOrZero returns t as a Unix timestamp, or 0 for the zero or pre-epoch
// time. The Secret Service uses 0 to mean "unknown"; converting negative
// timestamps directly would wrap to a huge uint64.
func unixOrZero(t time.Time) uint64 {
	if t.IsZero() || t.Unix() <= 0 {
		return 0
	}

	return uint64(t.Unix())
}

// Item implements org.freedesktop.Secret.Item.
type Item struct {
	svc        *Service
	store      Store
	collection string
	id         string
	path       dbus.ObjectPath

	props *itemProperties
}

// itemProperties implements org.freedesktop.DBus.Properties for an Item.
// Unlike godbus/prop, which uses dbus.Store's additive map merge (retaining
// deleted keys in map properties), itemProperties replaces Attributes
// atomically, returns cloned maps on reads, and emits EmitInvalidates for
// Attributes and Label so plaintext metadata is never broadcast on the bus.
type itemProperties struct {
	item *Item

	mu         sync.RWMutex
	locked     bool
	attributes map[string]string
	label      string
	created    uint64
	modified   uint64
}

func cloneStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}

	return out
}

func newItemProperties(item *Item, data *ItemData, isLocked bool) *itemProperties {
	p := &itemProperties{
		item:       item,
		locked:     isLocked,
		attributes: map[string]string{},
	}
	if !isLocked && data != nil {
		p.attributes = cloneStringMap(data.Attributes)
		p.label = data.Label
		p.created = unixOrZero(data.Created)
		p.modified = unixOrZero(data.Modified)
	}

	return p
}

// Get implements org.freedesktop.DBus.Properties.Get.
func (p *itemProperties) Get(iface, property string) (dbus.Variant, *dbus.Error) {
	if iface != ItemIface {
		return dbus.Variant{}, prop.ErrIfaceNotFound
	}

	p.mu.RLock()
	defer p.mu.RUnlock()

	switch property {
	case "Locked":
		return dbus.MakeVariant(p.locked), nil
	case "Attributes":
		return dbus.MakeVariant(cloneStringMap(p.attributes)), nil
	case "Label":
		return dbus.MakeVariant(p.label), nil
	case "Created":
		return dbus.MakeVariant(p.created), nil
	case "Modified":
		return dbus.MakeVariant(p.modified), nil
	default:
		return dbus.Variant{}, prop.ErrPropNotFound
	}
}

// GetAll implements org.freedesktop.DBus.Properties.GetAll.
func (p *itemProperties) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	if iface != ItemIface {
		return nil, prop.ErrIfaceNotFound
	}

	p.mu.RLock()
	defer p.mu.RUnlock()

	return map[string]dbus.Variant{
		"Locked":     dbus.MakeVariant(p.locked),
		"Attributes": dbus.MakeVariant(cloneStringMap(p.attributes)),
		"Label":      dbus.MakeVariant(p.label),
		"Created":    dbus.MakeVariant(p.created),
		"Modified":   dbus.MakeVariant(p.modified),
	}, nil
}

// Set implements org.freedesktop.DBus.Properties.Set.
func (p *itemProperties) Set(iface, property string, newv dbus.Variant) *dbus.Error {
	if iface != ItemIface {
		return prop.ErrIfaceNotFound
	}

	switch property {
	case "Locked", "Created", "Modified":
		return prop.ErrReadOnly
	case "Attributes":
		attrs, ok := newv.Value().(map[string]string)
		if !ok {
			return prop.ErrInvalidArg
		}

		return p.item.setAttributes(attrs)
	case "Label":
		label, ok := newv.Value().(string)
		if !ok {
			return prop.ErrInvalidArg
		}

		return p.item.setLabel(label)
	default:
		return prop.ErrPropNotFound
	}
}

// update atomically updates cached properties and emits a single
// PropertiesChanged signal containing only changed fields (with Attributes and
// Label reported strictly via invalidated_properties).
func (p *itemProperties) update(locked bool, attrs map[string]string, label string, created, modified uint64, updateCreated bool) {
	nextAttrs := cloneStringMap(attrs)

	p.mu.Lock()
	changed := map[string]dbus.Variant{}
	var invalidated []string

	if p.locked != locked {
		p.locked = locked
		changed["Locked"] = dbus.MakeVariant(locked)
	}
	if !attributesEqual(p.attributes, nextAttrs) {
		p.attributes = nextAttrs
		invalidated = append(invalidated, "Attributes")
	}
	if p.label != label {
		p.label = label
		invalidated = append(invalidated, "Label")
	}
	if updateCreated && p.created == 0 && created != 0 {
		p.created = created
	}
	if p.modified != modified {
		p.modified = modified
		changed["Modified"] = dbus.MakeVariant(modified)
	}
	p.mu.Unlock()

	if (len(changed) > 0 || len(invalidated) > 0) && p.item.svc.conn != nil {
		if err := p.item.svc.conn.Emit(p.item.path, PropertiesIface+".PropertiesChanged", ItemIface, changed, invalidated); err != nil {
			debug.Log("secret-service: emitting PropertiesChanged on %s: %s", p.item.path, err)
		}
	}
}

// itemKey identifies an exported item.
func itemKey(collection, id string) string {
	return collection + "/" + id
}

// ensureItem returns the exported item object, creating and exporting it on
// first use. When the owning collection is locked, it exports a locked
// placeholder without decrypting the secret on disk.
func (s *Service) ensureItem(ctx context.Context, collection, id string) (*Item, error) {
	if !isValidCollectionName(collection) || !isValidItemName(id) {
		return nil, fmt.Errorf("%w: %s/%s", errInvalidPath, collection, id)
	}

	p := ItemDBusPath(collection, id)
	unlock := s.lockPath(p)
	defer unlock()

	key := itemKey(collection, id)

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()

		return nil, fmt.Errorf("service is stopped")
	}
	if it, ok := s.items[key]; ok {
		s.mu.Unlock()

		return it, nil
	}
	s.mu.Unlock()

	store := s.storeFor(collection)

	coll, err := store.GetCollection(ctx, collection)
	if err != nil {
		return nil, err
	}

	var data *ItemData
	if coll.Locked {
		ids, ierr := store.Items(ctx, collection)
		if ierr != nil || !slices.Contains(ids, id) {
			return nil, fmt.Errorf("%w: %s/%s", errItemNotFound, collection, id)
		}
		data = &ItemData{ID: id}
	} else {
		data, err = store.GetItem(ctx, collection, id)
		if err != nil {
			return nil, err
		}
		defer clear(data.Secret)
	}

	it := &Item{
		svc:        s,
		store:      store,
		collection: collection,
		id:         id,
		path:       p,
	}

	if err := s.dbusExport(it, it.path, ItemIface); err != nil {
		return nil, fmt.Errorf("export item %s: %w", key, err)
	}

	if err := s.dbusExport(introspectable(itemIntrospection), it.path, IntrospectableIface); err != nil {
		_ = s.dbusExport(nil, it.path, ItemIface)

		return nil, fmt.Errorf("export item introspection %s: %w", key, err)
	}

	if err := it.exportProps(data, coll.Locked); err != nil {
		_ = s.dbusExport(nil, it.path, ItemIface)
		_ = s.dbusExport(nil, it.path, IntrospectableIface)

		return nil, err
	}

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		_ = s.dbusExport(nil, it.path, ItemIface)
		_ = s.dbusExport(nil, it.path, PropertiesIface)
		_ = s.dbusExport(nil, it.path, IntrospectableIface)

		return nil, fmt.Errorf("service is stopped")
	}
	s.items[key] = it
	s.mu.Unlock()

	return it, nil
}

// exportProps exports the item's D-Bus properties.
func (i *Item) exportProps(data *ItemData, isLocked bool) error {
	props := newItemProperties(i, data, isLocked)
	if err := i.svc.dbusExport(props, i.path, PropertiesIface); err != nil {
		return fmt.Errorf("export item properties: %w", err)
	}
	i.props = props

	return nil
}

// locked reports whether the item's collection is currently locked.
func (i *Item) locked(ctx context.Context) bool {
	data, err := i.store.GetCollection(ctx, i.collection)
	if err != nil {
		return true
	}

	return data.Locked
}

// clearUnlockedProps marks the item locked and clears cached plaintext
// Attributes and Label properties without decrypting from the store.
func (i *Item) clearUnlockedProps() {
	if i.props == nil {
		return
	}
	i.props.mu.RLock()
	mod := i.props.modified
	i.props.mu.RUnlock()
	i.props.update(true, nil, "", 0, mod, false)
}

func (i *Item) isRegistered() bool {
	i.svc.mu.Lock()
	cur, ok := i.svc.items[itemKey(i.collection, i.id)]
	stopped := i.svc.stopped
	i.svc.mu.Unlock()

	return ok && cur == i && !stopped
}

// refreshProps reloads and republishes only the item's mutable properties that
// actually changed. When the owning collection is locked, it clears unlocked
// metadata without decrypting the secret.
func (i *Item) refreshProps(ctx context.Context) {
	if ctx.Err() != nil || i.props == nil || !i.isRegistered() {
		return
	}

	if i.locked(ctx) {
		i.clearUnlockedProps()

		return
	}

	data, err := i.store.GetItem(ctx, i.collection, i.id)
	if err != nil || ctx.Err() != nil || !i.isRegistered() {
		if data != nil {
			clear(data.Secret)
		}

		return
	}
	defer clear(data.Secret)

	i.props.update(false, data.Attributes, data.Label, unixOrZero(data.Created), unixOrZero(data.Modified), true)
}

// load returns the item's current data from the store.
func (i *Item) load(ctx context.Context) (*ItemData, error) {
	return i.store.GetItem(ctx, i.collection, i.id)
}

// setAttributes persists an attribute change made via the Properties
// interface. It updates only the attributes field so a concurrent label or
// secret update is not reverted.
func (i *Item) setAttributes(attrs map[string]string) *dbus.Error {
	ctx := context.Background()
	coll, err := i.store.GetCollection(ctx, i.collection)
	if err != nil {
		return errNotFound(err)
	}
	if coll.Locked {
		return errLocked(fmt.Errorf("collection is locked: %s", i.collection))
	}

	if err := i.store.SetItemAttributes(ctx, i.collection, i.id, attrs); err != nil {
		return itemError(err)
	}

	i.refreshProps(ctx)
	i.svc.emitItemChanged(i.collection, i.path)

	return nil
}

// setLabel persists a label change made via the Properties interface. It
// updates only the label field so a concurrent attribute or secret update is
// not reverted.
func (i *Item) setLabel(label string) *dbus.Error {
	ctx := context.Background()
	coll, err := i.store.GetCollection(ctx, i.collection)
	if err != nil {
		return errNotFound(err)
	}
	if coll.Locked {
		return errLocked(fmt.Errorf("collection is locked: %s", i.collection))
	}

	if err := i.store.SetItemLabel(ctx, i.collection, i.id, label); err != nil {
		return itemError(err)
	}

	i.refreshProps(ctx)
	i.svc.emitItemChanged(i.collection, i.path)

	return nil
}

// GetSecret implements org.freedesktop.Secret.Item.GetSecret.
func (i *Item) GetSecret(sessionPath dbus.ObjectPath, sender dbus.Sender) (Secret, *dbus.Error) {
	ctx := context.Background()

	coll, err := i.store.GetCollection(ctx, i.collection)
	if err != nil {
		return Secret{}, errNotFound(err)
	}
	if coll.Locked {
		return Secret{}, errLocked(fmt.Errorf("collection is locked: %s", i.collection))
	}

	sess, err := i.svc.sessions.get(sessionPath, string(sender))
	if err != nil {
		return Secret{}, dbusError(errNoSession, err)
	}

	data, err := i.load(ctx)
	if err != nil {
		return Secret{}, errNotFound(err)
	}
	defer clear(data.Secret)

	params, ciphertext, err := sess.encrypt(data.Secret)
	if err != nil {
		return Secret{}, errUnsupported(err)
	}

	i.svc.notifyAccess(sender, data.Label)

	return Secret{
		Session:     sessionPath,
		Parameters:  params,
		Value:       ciphertext,
		ContentType: data.ContentType,
	}, nil
}

// SetSecret implements org.freedesktop.Secret.Item.SetSecret.
func (i *Item) SetSecret(secret Secret, sender dbus.Sender) *dbus.Error {
	ctx := context.Background()

	coll, err := i.store.GetCollection(ctx, i.collection)
	if err != nil {
		return errNotFound(err)
	}
	if coll.Locked {
		return errLocked(fmt.Errorf("collection is locked: %s", i.collection))
	}

	value, err := i.svc.decryptSecret(secret, sender)
	if err != nil {
		return secretError(err)
	}
	defer clear(value)

	// Update only the secret field so a concurrent label or attribute update
	// is not reverted.
	if err := i.store.SetItemSecret(ctx, i.collection, i.id, value, secret.ContentType); err != nil {
		return itemError(err)
	}

	i.refreshProps(ctx)
	i.svc.emitItemChanged(i.collection, i.path)

	return nil
}

// Delete implements org.freedesktop.Secret.Item.Delete.
func (i *Item) Delete() (dbus.ObjectPath, *dbus.Error) {
	ctx := context.Background()

	unlock := i.svc.lockPath(i.path)

	coll, err := i.store.GetCollection(ctx, i.collection)
	if err != nil {
		unlock()

		return NullPath, errNotFound(err)
	}
	if coll.Locked {
		unlock()

		return NullPath, errLocked(fmt.Errorf("collection is locked: %s", i.collection))
	}

	if err := i.store.DeleteItem(ctx, i.collection, i.id); err != nil {
		unlock()
		if errors.Is(err, errCollectionLocked) {
			return NullPath, errLocked(err)
		}

		return NullPath, errNotFound(err)
	}

	if i.svc.conn != nil {
		_ = i.svc.dbusExport(nil, i.path, ItemIface)
		_ = i.svc.dbusExport(nil, i.path, PropertiesIface)
		_ = i.svc.dbusExport(nil, i.path, IntrospectableIface)
	}

	i.svc.mu.Lock()
	delete(i.svc.items, itemKey(i.collection, i.id))
	i.svc.mu.Unlock()

	unlock()

	i.svc.emitCollectionSignal(i.collection, CollectionIface+".ItemDeleted", i.path)
	i.svc.serviceChanged(i.collection)

	if coll, ok := i.svc.collection(i.collection); ok {
		coll.refreshItems(ctx)
	}

	return NullPath, nil
}

// decryptSecret decrypts a D-Bus Secret using the session it references. The
// session must belong to the calling client. A session lookup failure is
// wrapped with errSessionNotFound so callers can return NoSession rather than
// NotSupported.
func (s *Service) decryptSecret(secret Secret, sender dbus.Sender) ([]byte, error) {
	sess, err := s.sessions.get(secret.Session, string(sender))
	if err != nil {
		return nil, err
	}

	return sess.decrypt(secret.Parameters, secret.Value)
}

// secretError maps a decryptSecret failure to the appropriate D-Bus error:
// NoSession for a missing/foreign/closed session, NotSupported for malformed
// ciphertext or parameters.
func secretError(err error) *dbus.Error {
	if errors.Is(err, errSessionNotFound) {
		return errNoSessionError(err)
	}

	return errUnsupported(err)
}

// emitItemChanged announces an item property change on its collection.
func (s *Service) emitItemChanged(collection string, p dbus.ObjectPath) {
	s.emitCollectionSignal(collection, CollectionIface+".ItemChanged", p)
	s.serviceChanged(collection)
}
