package dev.relay.platform.usage;

import org.springframework.amqp.core.BindingBuilder;
import org.springframework.amqp.core.Declarable;
import org.springframework.amqp.core.Declarables;
import org.springframework.amqp.core.DirectExchange;
import org.springframework.amqp.core.QueueBuilder;
import org.springframework.amqp.core.TopicExchange;
import org.springframework.amqp.rabbit.annotation.EnableRabbit;
import org.springframework.amqp.rabbit.connection.CachingConnectionFactory;
import org.springframework.amqp.rabbit.core.RabbitAdmin;
import org.springframework.beans.factory.SmartInitializingSingleton;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.autoconfigure.amqp.ConnectionFactoryCustomizer;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.scheduling.annotation.EnableScheduling;

import java.util.ArrayList;
import java.util.List;

@Configuration(proxyBeanMethods = false)
@EnableRabbit
@EnableScheduling
class UsageTopology {
    static final String EXCHANGE = "relay.usage.events";
    static final String ROUTING_KEY = "usage.completed";
    static final String BILLING = "relay.usage.billing";
    static final String ANALYTICS = "relay.usage.analytics";
    static final List<String> QUEUES = List.of(BILLING, ANALYTICS);

    @Bean
    ConnectionFactoryCustomizer boundedChannelOperations() {
        return factory -> factory.setChannelRpcTimeout(3000);
    }

    @Bean
    UsageRabbitAdmin usageRabbitAdmin(
            CachingConnectionFactory factory,
            @Value("${relay.usage.jobs-enabled:true}") boolean jobsEnabled,
            @Value("${relay.usage.listeners-enabled:true}") boolean listenersEnabled) {
        return new UsageRabbitAdmin(factory, jobsEnabled || listenersEnabled);
    }

    static final class UsageRabbitAdmin extends RabbitAdmin implements SmartInitializingSingleton {
        private final CachingConnectionFactory factory;
        private final boolean checkAtStartup;

        UsageRabbitAdmin(CachingConnectionFactory factory, boolean checkAtStartup) {
            super(factory);
            this.factory = factory;
            this.checkAtStartup = checkAtStartup;
            setRetryTemplate(null);
        }

        @Override
        public void afterSingletonsInstantiated() {
            // RabbitAdmin's connection listener declares all resources before jobs/listeners start.
            if (checkAtStartup) factory.createConnection().close();
        }

        @Override
        public void initialize() {
            try {
                super.initialize();
            } catch (RuntimeException failure) {
                // The factory caches the physical connection before notifying its listeners.
                // Discard a partially declared connection so all callers revalidate on reconnect.
                factory.resetConnection();
                throw failure;
            }
        }
    }

    @Bean
    Declarables usageResources() {
        var events = new TopicExchange(EXCHANGE);
        var dead = new DirectExchange("relay.usage.dead");
        List<Declarable> resources = new ArrayList<>(List.of(events, dead));
        for (String name : QUEUES) {
            var dlq = QueueBuilder.durable(name + ".dlq").quorum().build();
            var source =
                    QueueBuilder.durable(name)
                            .quorum()
                            .deadLetterExchange(dead.getName())
                            .deadLetterRoutingKey(dlq.getName())
                            .withArgument("x-overflow", "reject-publish")
                            .withArgument("x-dead-letter-strategy", "at-least-once")
                            .build();
            resources.addAll(
                    List.of(
                            dlq,
                            source,
                            BindingBuilder.bind(dlq).to(dead).with(dlq.getName()),
                            BindingBuilder.bind(source).to(events).with(ROUTING_KEY)));
        }
        return new Declarables(resources);
    }
}
