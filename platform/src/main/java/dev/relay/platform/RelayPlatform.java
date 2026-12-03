package dev.relay.platform;

import org.springframework.boot.SpringApplication;
import org.springframework.boot.autoconfigure.SpringBootApplication;
import org.springframework.scheduling.annotation.EnableScheduling;

@SpringBootApplication
@EnableScheduling
public class RelayPlatform {
    public static void main(String[] args) {
        SpringApplication.run(RelayPlatform.class, args);
    }
}
