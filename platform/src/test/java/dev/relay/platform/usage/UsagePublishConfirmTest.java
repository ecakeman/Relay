package dev.relay.platform.usage;

import static org.assertj.core.api.Assertions.assertThat;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.contains;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.Mockito.doAnswer;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.never;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.verifyNoMoreInteractions;
import static org.mockito.Mockito.when;

import org.junit.jupiter.api.Test;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.EnumSource;
import org.springframework.amqp.core.Message;
import org.springframework.amqp.core.ReturnedMessage;
import org.springframework.amqp.rabbit.connection.CorrelationData;
import org.springframework.amqp.rabbit.core.RabbitTemplate;

import java.io.IOException;
import java.util.Optional;
import java.util.UUID;

class UsagePublishConfirmTest {
    @Test
    void healthyPublisherOnlySendsAndConfirmsTheCurrentClaim() {
        var outbox = mock(UsageOutbox.class);
        var rabbit = mock(RabbitTemplate.class);
        var claim = new UsageOutbox.Claim(UUID.randomUUID(), UUID.randomUUID(), new byte[] {1});
        when(outbox.claim()).thenReturn(Optional.of(claim));
        doAnswer(
                        call -> {
                            Message message = call.getArgument(2);
                            CorrelationData correlation = call.getArgument(3);
                            assertThat(message.getMessageProperties().getMessageId())
                                    .isEqualTo(claim.requestId().toString());
                            assertThat(correlation.getId()).isEqualTo(claim.token().toString());
                            correlation
                                    .getFuture()
                                    .complete(new CorrelationData.Confirm(true, null));
                            return null;
                        })
                .when(rabbit)
                .send(
                        eq(UsageTopology.EXCHANGE),
                        eq(UsageTopology.ROUTING_KEY),
                        any(Message.class),
                        any(CorrelationData.class));

        assertThat(new UsagePublisher(outbox, rabbit).publishOne()).isTrue();
        verify(outbox).confirm(claim);
        verify(rabbit)
                .send(
                        eq(UsageTopology.EXCHANGE),
                        eq(UsageTopology.ROUTING_KEY),
                        any(Message.class),
                        any(CorrelationData.class));
        verifyNoMoreInteractions(rabbit);
    }

    enum Outcome {
        RETURNED_AND_ACKED("NO_ROUTE"), NACKED("negative acknowledgement"), LOST("connection lost");

        final String reason;

        Outcome(String reason) {
            this.reason = reason;
        }
    }

    @ParameterizedTest
    @EnumSource(Outcome.class)
    void failedOrIndeterminatePublishReleasesClaimForRetry(Outcome outcome) {
        var outbox = mock(UsageOutbox.class);
        var rabbit = mock(RabbitTemplate.class);
        var claim = new UsageOutbox.Claim(UUID.randomUUID(), UUID.randomUUID(), new byte[0]);
        when(outbox.claim()).thenReturn(Optional.of(claim));
        doAnswer(call -> {
            Message message = call.getArgument(2);
            CorrelationData result = call.getArgument(3);
            switch (outcome) {
                case RETURNED_AND_ACKED -> {
                    result.setReturned(new ReturnedMessage(message, 312, outcome.reason,
                            UsageTopology.EXCHANGE, UsageTopology.ROUTING_KEY));
                    result.getFuture().complete(new CorrelationData.Confirm(true, null));
                }
                case NACKED -> result.getFuture().complete(new CorrelationData.Confirm(false, outcome.reason));
                case LOST -> result.getFuture().completeExceptionally(new IOException(outcome.reason));
            }
            return null;
        }).when(rabbit).send(eq(UsageTopology.EXCHANGE), eq(UsageTopology.ROUTING_KEY),
                any(Message.class), any(CorrelationData.class));

        assertThat(new UsagePublisher(outbox, rabbit).publishOne()).isFalse();
        verify(outbox).retry(eq(claim), contains(outcome.reason));
        verify(outbox, never()).confirm(any());
    }
}
