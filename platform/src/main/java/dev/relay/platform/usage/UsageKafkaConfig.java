package dev.relay.platform.usage;

import org.apache.kafka.clients.admin.NewTopic;
import org.apache.kafka.common.config.TopicConfig;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.kafka.annotation.EnableKafka;
import org.springframework.kafka.config.ConcurrentKafkaListenerContainerFactory;
import org.springframework.kafka.config.TopicBuilder;
import org.springframework.kafka.core.ConsumerFactory;
import org.springframework.kafka.listener.ContainerProperties;
import org.springframework.kafka.listener.DefaultErrorHandler;
import org.springframework.scheduling.annotation.EnableScheduling;
import org.springframework.util.backoff.FixedBackOff;

import java.util.Map;

@Configuration
@EnableKafka
@EnableScheduling
class UsageKafkaConfig {
    @Bean
    NewTopic usageTopic(@Value("${relay.usage.topic:gateway-usage-events}") String topic) {
        return TopicBuilder.name(topic)
                .partitions(3)
                .replicas(1)
                .config(TopicConfig.RETENTION_MS_CONFIG, "604800000")
                .build();
    }

    @Bean
    ConcurrentKafkaListenerContainerFactory<Object, Object> usageKafkaFactory(
            ConsumerFactory<Object, Object> factory) {
        var listeners = new ConcurrentKafkaListenerContainerFactory<Object, Object>();
        listeners.setConsumerFactory(factory);
        listeners.getContainerProperties().setAckMode(ContainerProperties.AckMode.MANUAL_IMMEDIATE);
        listeners.getContainerProperties().setSyncCommits(true);
        var retries =
                new DefaultErrorHandler(new FixedBackOff(1_000L, FixedBackOff.UNLIMITED_ATTEMPTS));
        retries.setClassifications(Map.of(Exception.class, true), true);
        retries.setAckAfterHandle(false);
        listeners.setCommonErrorHandler(retries);
        return listeners;
    }
}
