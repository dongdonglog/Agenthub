package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/moying/agenthub/internal/store"
)

// TestConversationLeaseIsPerOwner 守住「租约只能被它的持有者释放/续期」。
//
// @remarks 钉死的坑：租约的 owner 曾是进程级，于是「上一轮运行的释放」会把
// 「下一轮刚拿到的租约」一起删掉。新运行 10 秒后首次续租发现行没了，被判
// 「租约丢失」而中止，用户看到的是「收到停止指令」。这条用例要求不同 owner
// 之间互不可见、互不可删。
func TestConversationLeaseIsPerOwner(t *testing.T) {
	url := testDatabaseURL(t)
	ctx := context.Background()
	db, err := store.Open(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(ctx, db, "../../migrations"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `TRUNCATE conversation_lease`); err != nil {
		t.Fatal(err)
	}

	j := store.NewJournal(db)
	const conv = "tenant:oc:ou_user"
	const ttl = 15 * time.Minute

	// 第一轮运行拿到租约
	oldOwner := "proc#run1"
	held, err := j.TryAcquireConversationLease(ctx, conv, oldOwner, ttl)
	if err != nil || !held {
		t.Fatalf("首次申请应成功：held=%v err=%v", held, err)
	}

	// 第二轮运行（不同 owner）在旧租约仍有效时不能接管。
	//
	// @remarks 旧实现用进程级 owner，此处的 owner 相等，于是「新运行」会直接
	// 覆盖旧租约；随后旧运行的延迟释放按 owner 删除，正好删掉新租约。
	// 每次运行唯一 owner 后，这种接管不再发生。
	newOwner := "proc#run2"
	held, err = j.TryAcquireConversationLease(ctx, conv, newOwner, ttl)
	if err != nil {
		t.Fatal(err)
	}
	if held {
		t.Fatal("旧租约仍有效时，新运行不应接管同一会话")
	}

	// 旧运行释放后，新运行才能拿到，且此后旧 owner 无法再影响它
	if err := j.ReleaseConversationLease(ctx, conv, oldOwner); err != nil {
		t.Fatal(err)
	}
	held, err = j.TryAcquireConversationLease(ctx, conv, newOwner, ttl)
	if err != nil || !held {
		t.Fatalf("旧运行释放后新运行应能拿到租约：held=%v err=%v", held, err)
	}
	if err := j.ReleaseConversationLease(ctx, conv, oldOwner); err != nil {
		t.Fatal(err)
	}
	held, err = j.RenewConversationLease(ctx, conv, newOwner, ttl)
	if err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Fatal("新运行的租约被上一轮的重复释放误删了")
	}

	// 新持有者释放后，第三方才能拿到
	if err := j.ReleaseConversationLease(ctx, conv, newOwner); err != nil {
		t.Fatal(err)
	}
	held, err = j.TryAcquireConversationLease(ctx, conv, "proc#run3", ttl)
	if err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Fatal("持有者释放后应可被其它运行申请")
	}
}
