package nsregistry

// The link repairs owed after moves: one entry from a move until its referrers have been
// repointed. An entry goes with its project when that is renamed or moved, in the same
// transaction as the registry's own record of it, and is dropped with a removed one.

import (
	"encoding/binary"
	"encoding/json"
	"fmt"

	bolt "go.etcd.io/bbolt"
)

const linkRepairBucket = "link_repairs"

// LinkRepair is a repair owed in one project: the links that name Src are to name Dst.
type LinkRepair struct {
	ID        uint64 `json:"-"`
	Namespace string `json:"namespace"`
	Project   string `json:"project"`
	Src       string `json:"src"`
	Dst       string `json:"dst"`
}

// AddLinkRepair records the repair a move owes. A repair already owed to the name moved from
// is owed to the new name from now on, and one that this brings back to its own name is owed
// no more.
func (r *Registry) AddLinkRepair(l LinkRepair) error {
	return r.db.Update(func(tx *bolt.Tx) error {
		if err := eachLinkRepair(tx, func(have *LinkRepair) bool {
			if have.Namespace == l.Namespace && have.Project == l.Project && have.Dst == l.Src {
				have.Dst = l.Dst
			}
			return have.Src != have.Dst
		}); err != nil {
			return err
		}
		b := tx.Bucket([]byte(linkRepairBucket))
		n, err := b.NextSequence()
		if err != nil {
			return err
		}
		l.ID = n
		return putLinkRepair(b, l)
	})
}

// LinkRepairs returns the repairs owed, in the order they came to be.
func (r *Registry) LinkRepairs() (out []LinkRepair, err error) {
	err = r.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(linkRepairBucket)).ForEach(func(k, v []byte) error {
			l, err := linkRepair(k, v)
			out = append(out, l)
			return err
		})
	})
	return out, err
}

// ClearLinkRepair removes a repair, if it is still owed as it was read: one that a later move
// has since pointed elsewhere stays.
func (r *Registry) ClearLinkRepair(l LinkRepair) error {
	return r.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(linkRepairBucket))
		k := binary.BigEndian.AppendUint64(nil, l.ID)
		v := b.Get(k)
		if v == nil {
			return nil
		}
		have, err := linkRepair(k, v)
		if err != nil || have != l {
			return err
		}
		return b.Delete(k)
	})
}

// eachLinkRepair offers every repair to change, which may give it a new name for what it names,
// and drops those it says are owed no more.
func eachLinkRepair(tx *bolt.Tx, change func(*LinkRepair) (keep bool)) error {
	b := tx.Bucket([]byte(linkRepairBucket))
	var all []LinkRepair
	if err := b.ForEach(func(k, v []byte) error {
		l, err := linkRepair(k, v)
		all = append(all, l)
		return err
	}); err != nil {
		return err
	}
	for _, was := range all {
		now := was
		if !change(&now) {
			if err := b.Delete(binary.BigEndian.AppendUint64(nil, was.ID)); err != nil {
				return err
			}
		} else if now != was {
			if err := putLinkRepair(b, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func linkRepair(k, v []byte) (LinkRepair, error) {
	var l LinkRepair
	if err := json.Unmarshal(v, &l); err != nil {
		return l, fmt.Errorf("nsregistry: decode link repair: %w", err)
	}
	l.ID = binary.BigEndian.Uint64(k)
	return l, nil
}

func putLinkRepair(b *bolt.Bucket, l LinkRepair) error {
	val, err := json.Marshal(&l)
	if err != nil {
		return fmt.Errorf("nsregistry: encode link repair: %w", err)
	}
	return b.Put(binary.BigEndian.AppendUint64(nil, l.ID), val)
}
