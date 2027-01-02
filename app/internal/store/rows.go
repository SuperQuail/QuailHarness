package store

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/superquail/quailharness/app/internal/store/ent"
	"github.com/superquail/quailharness/app/internal/store/ent/record"
)

func recordID(bucket, key string) string {
	h := sha256.New()
	h.Write([]byte(bucket))
	h.Write([]byte{0})
	h.Write([]byte(key))
	return hex.EncodeToString(h.Sum(nil))
}

func recordBytes(r *ent.Record) []byte {
	if r.Data == nil {
		return nil
	}
	return *r.Data
}

func (t *Tx) RecordGet(bucket, key string) ([]byte, bool, error) {
	row, err := t.Client.Record.Query().Where(record.BucketEQ(bucket), record.RecordKeyEQ(key)).Only(t.Ctx)
	if ent.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return recordBytes(row), true, nil
}

func (t *Tx) RecordList(bucket string) (map[string][]byte, error) {
	rows, err := t.Client.Record.Query().Where(record.BucketEQ(bucket)).All(t.Ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(rows))
	for _, row := range rows {
		out[row.RecordKey] = recordBytes(row)
	}
	return out, nil
}

func (t *Tx) RecordPut(bucket, key string, data []byte) error {
	id := recordID(bucket, key)
	update := t.Client.Record.Update().Where(record.IDEQ(id)).AddVersion(1)
	if data == nil {
		update.ClearData()
	} else {
		update.SetData(data)
	}
	if n, err := update.Save(t.Ctx); err != nil || n != 0 {
		return err
	}
	create := t.Client.Record.Create().SetID(id).SetBucket(bucket).SetRecordKey(key)
	if data != nil {
		create.SetData(data)
	}
	return create.Exec(t.Ctx)
}

func (t *Tx) RecordDelete(bucket, key string) error {
	_, err := t.Client.Record.Delete().Where(record.BucketEQ(bucket), record.RecordKeyEQ(key)).Exec(t.Ctx)
	return err
}
