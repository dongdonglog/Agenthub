package feishu

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/moying/agenthub/internal/agent"
	"github.com/moying/agenthub/internal/channel"
	"github.com/moying/agenthub/internal/core"
)

func TestAdminInterventionSkipsUserAllowlist(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := NewDispatcher(core.New(nil, nil, logger), Options{
		AllowedUsers:   []string{"allowed-user"},
		AdminOpenIDs:   []string{"admin-user"},
		RequireMention: true,
	}, logger)
	msg := channel.Inbound{
		Chat:              channel.Chat{ID: "oc_group", Kind: "group"},
		Sender:            channel.Sender{OpenID: "admin-user"},
		AdminIntervention: true,
	}
	if ok, reason := d.allowed(msg); !ok {
		t.Fatalf("admin intervention should bypass user/mention checks: %s", reason)
	}
	if !d.isAdmin("admin-user") || d.isAdmin("other") {
		t.Fatal("admin set mismatch")
	}
}

type dispatchCaptureChannel struct{ last string }

func (c *dispatchCaptureChannel) SendText(_ context.Context, out channel.Outbound) (channel.Receipt, error) {
	c.last = out.Text
	return channel.Receipt{ExternalID: "om_bot"}, nil
}

func TestAdminQuoteInterventionRoutesToTarget(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ch := &dispatchCaptureChannel{}
	engine := core.New(agent.Echo{}, ch, logger)
	ctx := context.Background()
	if _, err := engine.Submit(ctx, channel.Inbound{
		Channel: "feishu", Tenant: "tenant", ExternalID: "om_user",
		Chat:   channel.Chat{ID: "oc_group", Kind: "group"},
		Sender: channel.Sender{OpenID: "user"}, Text: "第一问", MsgType: "text",
	}); err != nil {
		t.Fatal(err)
	}
	if err := engine.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if ch.last == "" {
		t.Fatal("expected bot reply")
	}

	d := NewDispatcher(engine, Options{
		BotOpenID: "bot", RequireMention: true,
		AllowedUsers: []string{"user"}, AdminOpenIDs: []string{"admin"},
	}, logger)
	payload := &Payload{
		Schema: "2.0",
		Header: Header{EventID: "ev-admin", EventType: "im.message.receive_v1", TenantKey: "tenant"},
	}
	payload.Event.Sender.SenderID.OpenID = "admin"
	payload.Event.Sender.SenderType = "user"
	payload.Event.Message = Message{
		MessageID: "om_admin", ChatID: "oc_group", ChatType: "group", MessageType: "text",
		Content: `{"text":"补充一句"}`, ParentID: "om_bot",
	}
	if err := d.HandleEvent(ctx, payload); err != nil {
		t.Fatal(err)
	}
	target := engine.Messages("tenant:oc_group:user")
	if len(target) != 3 || target[2].Text != "补充一句" || !target[2].SentByAdmin {
		t.Fatalf("target = %+v", target)
	}
	if got := engine.Messages("tenant:oc_group:admin"); len(got) != 0 {
		t.Fatalf("admin conv = %+v", got)
	}
}

func TestReviewCommandDoesNotEnterHistory(t *testing.T) {
	eng := core.New(agent.Echo{}, nil, slog.Default())
	seen := false
	d := NewDispatcher(eng, Options{AllowedUsers: []string{"user"}, Review: func(_ context.Context, m channel.Inbound) (string, string) {
		seen = true
		if m.Chat.Kind != "p2p" || m.Tenant != "tenant" || m.Sender.OpenID != "user" {
			t.Fatal("invalid private identity")
		}
		return "owner", "本人命令"
	}}, slog.Default())
	p := &Payload{Schema: "2.0", Header: Header{EventType: "im.message.receive_v1", TenantKey: "tenant"}}
	p.Event.Sender.SenderType = "user"
	p.Event.Message = Message{MessageID: "msg", ChatID: "chat", ChatType: "p2p", MessageType: "text", Content: `{"text":"/review bind"}`}
	p.Event.Sender.SenderID.OpenID = "other"
	if err := d.HandleEvent(context.Background(), p); err != nil || seen {
		t.Fatal("allowlist bypass")
	}
	p.Event.Sender.SenderID.OpenID = "user"
	if err := d.HandleEvent(context.Background(), p); err != nil || !seen || len(eng.Messages("tenant:chat:user")) > 0 {
		t.Fatal("private command was queued")
	}
}

func TestReviewTextPosts(t *testing.T) {
	for _, tc := range []struct {
		raw    string
		accept bool
	}{
		{`{"content":[[{"tag":"text","text":"/review on","style":["bold"]}]],"content_v2":[[{"tag":"text","text":"/review on"}]]}`, true},
		{`{"content":[[{"tag":"text","text":"1. "},{"tag":"text","text":"排队"}],[{"tag":"text","text":"2. "}]]}`, true},
		{`{"content":[[{"tag":"text","text":"/review on"},{"tag":"img"}]]}`, false},
		{`{"content":[[{"tag":"text","text":"/review on"}]],"content_v2":[[{"tag":"quote"}]]}`, false},
		{`{"content":[[{"tag":"text","text":"x"},{"tag":"a"}]]}`, false},
		{`{"content":[[{"tag":"text","text":"x"},{"tag":"at"}]]}`, false},
	} {
		seen := false
		d := NewDispatcher(core.New(agent.Echo{}, nil, slog.Default()), Options{Review: func(_ context.Context, m channel.Inbound) (string, string) {
			seen = true
			if (m.MsgType == "text") != tc.accept {
				t.Errorf("unexpected type %s for %s", m.MsgType, tc.raw)
			}
			return "", "handled"
		}}, nil)
		p := &Payload{Header: Header{EventType: "im.message.receive_v1", TenantKey: "t"}}
		p.Event.Sender.SenderType = "user"
		p.Event.Sender.SenderID.OpenID = "u"
		p.Event.Message = Message{MessageID: "m", ChatID: "c", ChatType: "p2p", MessageType: "post", Content: tc.raw}
		if err := d.HandleEvent(context.Background(), p); err != nil || !seen {
			t.Fatal("missing dispatch")
		}
		p.Event.Message.ParentID = "quoted"
		if reviewTextPost(p.Event.Message) {
			t.Fatal("quote accepted")
		}
	}
}

func TestExplicitSearchUsesNormalQueue(t *testing.T) {
	eng := core.New(agent.Echo{}, nil, nil)
	d := NewDispatcher(eng, Options{AllowedUsers: []string{"reader"}, Review: func(_ context.Context, m channel.Inbound) (string, string) { return "review-owner", "" }}, slog.Default())
	p := &Payload{Header: Header{EventType: "im.message.receive_v1", TenantKey: "tt"}}
	p.Event.Sender.SenderType = "user"
	p.Event.Sender.SenderID.OpenID = "reader"
	for _, m := range []Message{
		{MessageID: "one", MessageType: "text", Content: `{"text":"/search k8s"}`},
		{MessageID: "two", MessageType: "post", Content: `{"content":[[{"tag":"text","text":"联网搜索：容器"}]]}`},
		{MessageID: "three", MessageType: "text", Content: `{"text":"解释 /search 命令"}`},
		{MessageID: "four", MessageType: "text", ParentID: "parent", Content: `{"text":"/search quoted"}`},
	} {
		m.ChatType = "p2p"
		m.ChatID = "chat"
		p.Event.Message = m
		if e := d.HandleEvent(context.Background(), p); e != nil {
			t.Fatal(e)
		}
	}
	msgs := eng.Messages("tt:chat:reader")
	if len(msgs) != 3 || msgs[0].MsgType != channel.SearchType || msgs[1].MsgType != channel.SearchType || msgs[0].ReviewOwner != "" || msgs[2].MsgType != "text" {
		t.Fatalf("bad search routing %+v", msgs)
	}
}
