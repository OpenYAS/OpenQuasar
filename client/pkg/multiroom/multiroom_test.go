package multiroom

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"
)

func TestMultiroomManager_BroadcastAndReceive(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Создаем Master и Slave
	mMaster := NewManager(0, nil, nil)
	mSlave := NewManager(0, nil, nil)

	if err := mMaster.Start(ctx); err != nil {
		t.Fatalf("start master: %v", err)
	}
	defer mMaster.Close()

	if err := mSlave.Start(ctx); err != nil {
		t.Fatalf("start slave: %v", err)
	}
	defer mSlave.Close()

	slaveAddr := net.JoinHostPort("127.0.0.1", fmt.Sprint(mSlave.conn.LocalAddr().(*net.UDPAddr).Port))
	mMaster.SetPeers([]string{slaveAddr})
	mMaster.SetRole(RoleMaster, "session_test_123")
	mSlave.SetRole(RoleSlave, "session_test_123")

	time.Sleep(50 * time.Millisecond)

	// 2. Отправляем команду
	err := mMaster.BroadcastCommand("pause", "", 0)
	if err != nil {
		t.Fatalf("broadcast error: %v", err)
	}

	time.Sleep(100 * time.Millisecond)
}

func TestMultiroomManager_StandaloneIgnoresCommands(t *testing.T) {
	m := NewManager(0, nil, nil)
	// role is RoleStandalone by default

	// handleMessage with play command must not execute on standalone
	m.handleMessage(Message{
		SessionID: "sess_1",
		SeqNum:    1,
		Command:   "play",
		URL:       "http://fixture.invalid/audio",
	}, "127.0.0.1:12345")

	if m.lastSeq != 0 {
		t.Fatalf("standalone node should not process sequence: got %d", m.lastSeq)
	}
}

func TestMultiroomManager_SlaveRejectsWrongSessionAndReplay(t *testing.T) {
	m := NewManager(0, nil, nil)
	m.SetPeers([]string{"127.0.0.1:11111"})
	m.SetRole(RoleSlave, "correct_session")

	// Message with wrong session must be rejected
	m.handleMessage(Message{
		SessionID: "wrong_session",
		SeqNum:    1,
		Command:   "pause",
	}, "127.0.0.1:11111")
	if m.lastSeq != 0 {
		t.Fatalf("wrong session accepted")
	}

	// Message with correct session and seq 1 accepted
	m.handleMessage(Message{
		SessionID: "correct_session",
		SeqNum:    1,
		Command:   "pause",
	}, "127.0.0.1:11111")
	if m.lastSeq != 1 {
		t.Fatalf("valid message rejected: lastSeq=%d", m.lastSeq)
	}

	// Replay with seq 1 or older must be rejected
	m.handleMessage(Message{
		SessionID: "correct_session",
		SeqNum:    1,
		Command:   "pause",
	}, "127.0.0.1:11111")
	if m.lastSeq != 1 {
		t.Fatalf("replay message changed seq: %d", m.lastSeq)
	}

	// Message from unlisted peer must be rejected
	m.handleMessage(Message{
		SessionID: "correct_session",
		SeqNum:    2,
		Command:   "pause",
	}, "127.0.0.1:99999")
	if m.lastSeq != 1 {
		t.Fatalf("unlisted peer accepted")
	}
}

func TestMultiroomManager_CloseIdempotent(t *testing.T) {
	m := NewManager(0, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := m.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}

	if err := m.Close(); err != nil {
		t.Fatalf("first close failed: %v", err)
	}

	// Repeated close must not return error or panic
	if err := m.Close(); err != nil {
		t.Fatalf("second close failed: %v", err)
	}
}
