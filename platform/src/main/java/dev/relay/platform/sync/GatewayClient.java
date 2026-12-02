package dev.relay.platform.sync;

import dev.relay.gateway.v1.GatewayControlGrpc;
import dev.relay.gateway.v1.KeyState;
import dev.relay.gateway.v1.ModelState;
import dev.relay.gateway.v1.ReadUsagePageRequest;
import dev.relay.gateway.v1.UsagePage;
import io.grpc.ChannelCredentials;
import io.grpc.Grpc;
import io.grpc.InsecureChannelCredentials;
import io.grpc.ManagedChannel;
import io.grpc.Metadata;
import io.grpc.TlsChannelCredentials;
import io.grpc.stub.MetadataUtils;
import jakarta.annotation.PreDestroy;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.stereotype.Component;

import java.io.File;
import java.io.IOException;
import java.util.concurrent.TimeUnit;

@Component
public class GatewayClient implements AutoCloseable {
    private final ManagedChannel channel;
    private final GatewayControlGrpc.GatewayControlBlockingStub control;

    public GatewayClient(
            @Value("${relay.gateway-grpc-target}") String target,
            @Value("${relay.internal-token}") String token,
            @Value("${relay.gateway-grpc-tls-ca:}") String caFile) throws IOException {
        if (token.isBlank()) throw new IllegalArgumentException("INTERNAL_TOKEN must be set");
        ChannelCredentials credentials = caFile.isBlank()
                ? InsecureChannelCredentials.create()
                : TlsChannelCredentials.newBuilder().trustManager(new File(caFile)).build();
        channel = Grpc.newChannelBuilder(target, credentials).maxInboundMessageSize(64 << 20).build();
        var metadata = new Metadata();
        metadata.put(Metadata.Key.of("x-internal-token", Metadata.ASCII_STRING_MARSHALLER), token);
        control = GatewayControlGrpc.newBlockingStub(channel)
                .withInterceptors(MetadataUtils.newAttachHeadersInterceptor(metadata));
    }

    public void putKey(KeyState state) {
        control.withDeadlineAfter(3, TimeUnit.SECONDS).applyKeyState(state);
    }

    public void putModel(ModelState state) {
        control.withDeadlineAfter(3, TimeUnit.SECONDS).applyModelState(state);
    }

    public UsagePage readUsagePage(long after, int limit) {
        return control.withDeadlineAfter(5, TimeUnit.SECONDS).readUsagePage(
                ReadUsagePageRequest.newBuilder().setAfter(after).setLimit(limit).build());
    }

    @Override
    @PreDestroy
    public void close() {
        channel.shutdown();
        try {
            if (!channel.awaitTermination(3, TimeUnit.SECONDS)) channel.shutdownNow();
        } catch (InterruptedException ex) {
            channel.shutdownNow();
            Thread.currentThread().interrupt();
        }
    }
}
