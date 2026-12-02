package dev.relay.platform.usage;

import org.springframework.amqp.core.MessageBuilder;
import org.springframework.amqp.core.MessageDeliveryMode;
import org.springframework.amqp.core.MessageProperties;
import org.springframework.amqp.rabbit.connection.CorrelationData;
import org.springframework.amqp.rabbit.core.RabbitTemplate;
import org.springframework.stereotype.Service;

import java.util.concurrent.TimeUnit;

@Service
class UsagePublisher {
    private final UsageOutbox outbox;
    private final RabbitTemplate rabbit;

    UsagePublisher(UsageOutbox outbox, RabbitTemplate rabbit) {
        this.outbox = outbox;
        this.rabbit = rabbit;
    }

    public boolean publishOne() {
        var pending = outbox.claim();
        if (pending.isEmpty()) return false;
        var claim = pending.get();
        try {
            publish(claim);
        } catch (Exception ex) {
            if (ex instanceof InterruptedException) Thread.currentThread().interrupt();
            outbox.retry(claim, UsagePipeline.reason(ex));
            return false;
        }
        // A crash here leaves the lease reclaimable. Each consumer deduplicates by requestId.
        outbox.confirm(claim);
        return true;
    }

    void publish(UsageOutbox.Claim claim) throws Exception {
        // Mandatory returns detect zero routes. Ensure both fixed bindings exist before each send.
        rabbit.execute(
                channel -> {
                    for (String queue : UsageTopology.QUEUES) {
                        channel.queueBind(queue, UsageTopology.EXCHANGE, UsageTopology.ROUTING_KEY);
                    }
                    return null;
                });
        var message =
                MessageBuilder.withBody(claim.payload())
                        .setContentType(MessageProperties.CONTENT_TYPE_JSON)
                        .setDeliveryMode(MessageDeliveryMode.PERSISTENT)
                        .setMessageId(claim.requestId().toString())
                        .build();
        var correlation = new CorrelationData(claim.token().toString());
        rabbit.send(UsageTopology.EXCHANGE, UsageTopology.ROUTING_KEY, message, correlation);
        var confirm = correlation.getFuture().get(5, TimeUnit.SECONDS);
        if (!confirm.isAck())
            throw new IllegalStateException("Broker rejected the publish: " + confirm.getReason());
        if (correlation.getReturned() != null) {
            throw new IllegalStateException(
                    "Unroutable usage event: " + correlation.getReturned().getReplyText());
        }
    }
}
