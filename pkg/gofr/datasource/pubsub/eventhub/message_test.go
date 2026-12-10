package eventhub

import (
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azeventhubs"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// TestMessage_Commit checks both outcomes of a checkpoint update, and that a message without a
// checkpointer is safe to commit. The strict mock logger fails the test on any unexpected log.
func TestMessage_Commit(t *testing.T) {
	event := &azeventhubs.ReceivedEventData{EventData: azeventhubs.EventData{Body: []byte("m")}}

	testCases := []struct {
		name         string
		checkpointer *fakePartition
		setupMocks   func(logger *MockLogger)
		expectedCall int
	}{
		{
			name:       "no_checkpointer",
			setupMocks: func(*MockLogger) {},
		},
		{
			name:         "checkpoint_updated",
			checkpointer: &fakePartition{},
			setupMocks: func(logger *MockLogger) {
				logger.EXPECT().Debugf("Message committed via processor checkpoint (MessageID: %v)", event.MessageID)
			},
			expectedCall: 1,
		},
		{
			name:         "checkpoint_fails",
			checkpointer: &fakePartition{checkpointErr: errHealthProbe},
			setupMocks: func(logger *MockLogger) {
				logger.EXPECT().Errorf("failed to acknowledge event with eventID %v: %v", event.MessageID, errHealthProbe)
			},
			expectedCall: 1,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mockLogger := NewMockLogger(gomock.NewController(t))
			tc.setupMocks(mockLogger)

			msg := &Message{event: event, logger: mockLogger}

			if tc.checkpointer != nil {
				msg.processor = tc.checkpointer
			}

			msg.Commit()

			if tc.checkpointer != nil {
				require.Len(t, tc.checkpointer.checkpointed, tc.expectedCall)
			}
		})
	}
}
