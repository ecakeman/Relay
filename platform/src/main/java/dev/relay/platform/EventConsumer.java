package dev.relay.platform;

import com.fasterxml.jackson.core.JsonProcessingException;
import com.fasterxml.jackson.databind.ObjectMapper;

import org.apache.kafka.clients.consumer.ConsumerRecord;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.dao.DataIntegrityViolationException;
import org.springframework.kafka.annotation.KafkaListener;
import org.springframework.kafka.core.KafkaTemplate;
import org.springframework.kafka.listener.DefaultErrorHandler;
import org.springframework.stereotype.Component;
import org.springframework.util.backoff.FixedBackOff;

import java.util.concurrent.TimeUnit;

@Component
class EventConsumer {
    private final ObjectMapper json;
    private final EventStore store;
    private final KafkaTemplate<String, String> kafka;

    EventConsumer(ObjectMapper json, EventStore store, KafkaTemplate<String, String> kafka) {
        this.json = json;
        this.store = store;
        this.kafka = kafka;
    }

    @KafkaListener(topics = {"relay.runtime-events", "relay.config-ack"})
    public void consume(ConsumerRecord<String, String> record) throws Exception {
        try {
            if (record.value() == null) throw ApiFault.invalid("Empty event");
            var event = json.readTree(record.value());
            if (event == null || !event.isObject()) throw ApiFault.invalid("Invalid event");
            store.accept(record.topic(), event);
        } catch (JsonProcessingException
                | ApiFault
                | ArithmeticException
                | DataIntegrityViolationException ex) {
            store.rejected(record.topic(), record.partition(), record.offset());
            var summary =
                    json.createObjectNode()
                            .put("topic", record.topic())
                            .put("partition", record.partition())
                            .put("offset", record.offset())
                            .put("reason", "invalid_event");
            String key = record.topic() + "/" + record.partition() + "/" + record.offset();
            kafka.send("relay.dead-letter", key, summary.toString()).get(15, TimeUnit.SECONDS);
        }
    }
}

@Configuration(proxyBeanMethods = false)
class ConsumerRecovery {
    @Bean
    DefaultErrorHandler retryTransientFailures() {
        // Poison records are sanitized and persisted by EventConsumer. A database or
        // broker outage should keep the offset pending until the dependency recovers.
        return new DefaultErrorHandler(new FixedBackOff(1500L, FixedBackOff.UNLIMITED_ATTEMPTS));
    }
}
