package thalovant

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAQuestionIsWithdrawnOnlyBeforeItsFirstByte(t *testing.T) {
	soon := time.Now().Add(time.Minute)
	queued := &questionSend{by: soon}
	if !queued.withdraw() {
		t.Fatal("a queued question could not be withdrawn")
	}
	if err := queued.begin(); !errors.Is(err, errNothingSent) || !errors.Is(err, ErrTimeout) {
		t.Fatalf("a withdrawn question may be written: %v", err)
	}
	begun := &questionSend{by: soon}
	if err := begun.begin(); err != nil {
		t.Fatal(err)
	}
	if begun.withdraw() {
		t.Fatal("a question being written was called unsent")
	}
	late := &questionSend{by: time.Now()}
	if err := late.begin(); !errors.Is(err, errNothingSent) {
		t.Fatalf("a question may be written at its deadline: %v", err)
	}
	var other *questionSend
	other.queue()
	if err := other.begin(); err != nil {
		t.Fatalf("a send that is no question was refused: %v", err)
	}
}

// The transports look again once they hold their own send lock.
func TestAQuestionBehindAFrameIsNotWrittenAfterItsTime(t *testing.T) {
	channel := &noiseChannel{}
	channel.mu.Lock()
	for name, write := range map[string]func(context.Context) error{
		"wss": func(ctx context.Context) error {
			f := newWSSLifecycleFixture(t, false, false)
			if err := f.transport.Connect(context.Background()); err != nil {
				t.Fatal(err)
			}
			_ = f.transport.writeMu.Lock(context.Background())
			defer f.transport.writeMu.Unlock()
			return f.transport.EmitBus(ctx, EventRecognizerLoopUtterance, Data{}, nil)
		},
		"noise": func(ctx context.Context) error { return channel.send(ctx, HiveMessage{}) },
		"https": func(ctx context.Context) error {
			transport := NewHTTPTransport(Identity{})
			_ = transport.lifecycleMu.Lock(context.Background())
			return transport.EmitBus(ctx, EventRecognizerLoopUtterance, Data{}, nil)
		},
		"mqtt": func(ctx context.Context) error {
			transport := &MQTTTransport{}
			_ = transport.lifecycleMu.Lock(context.Background())
			return transport.EmitBus(ctx, EventRecognizerLoopUtterance, Data{}, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			send := &questionSend{by: time.Now().Add(time.Second)}
			ctx, cancel := context.WithTimeout(withQuestionSend(context.Background(), send), 10*time.Second)
			defer cancel()
			// As Client.emit does before it hands the question over.
			if err := send.begin(); err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			err := write(ctx)
			if !errors.Is(err, errNothingSent) || time.Since(began) > 5*time.Second {
				t.Fatalf("after %v: %v, want nothing sent once its time is over", time.Since(began), err)
			}
			if !send.withdraw() {
				t.Fatal("a question that never got the lock counts as written")
			}
		})
	}
}

// The client goes on with the session's deadline and starts no clock of its own.
func TestAClientKeepsTheSessionsDeadlineForAQuestion(t *testing.T) {
	transport := newScriptedTransport(true)
	client := &Client{Transport: transport}
	session := questionSession(t, func(context.Context) (HubSessionClient, error) { return client, nil })
	if _, err := session.Ask(context.Background(), "first", AskOptions{}); err != nil {
		t.Fatal(err)
	}
	client.replyIDsMu.Lock()
	timer := time.AfterFunc(300*time.Millisecond, client.replyIDsMu.Unlock)
	defer timer.Stop()
	_, err := session.Ask(context.Background(), "second", AskOptions{RequestOptions: RequestOptions{Timeout: 200 * time.Millisecond}})
	if !errors.Is(err, ErrTimeout) || transport.questions.Load() != 1 || transport.disconnects.Load() != 0 {
		t.Fatalf("%v, %d questions written, %d disconnects; want ErrTimeout, only the first question and the link kept", err, transport.questions.Load(), transport.disconnects.Load())
	}
}
