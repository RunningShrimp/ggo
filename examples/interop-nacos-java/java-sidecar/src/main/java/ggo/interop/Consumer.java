package ggo.interop;

import com.fasterxml.jackson.databind.ObjectMapper;
import java.io.IOException;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.time.Duration;
import java.util.Arrays;
import java.util.Map;
import org.springframework.boot.SpringApplication;
import org.springframework.boot.autoconfigure.SpringBootApplication;
import org.springframework.cloud.client.discovery.DiscoveryClient;
import org.springframework.cloud.client.discovery.EnableDiscoveryClient;
import org.springframework.http.HttpStatus;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RequestHeader;
import org.springframework.web.bind.annotation.RestController;
import org.springframework.web.server.ResponseStatusException;

@SpringBootApplication
@EnableDiscoveryClient
@RestController
public class Consumer {
    private final DiscoveryClient discovery;
    private final ObjectMapper json;
    private final boolean compose = "1".equals(System.getenv("GGO_COMPOSE"));
    private final HttpClient http = HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(2)).build();

    public Consumer(DiscoveryClient discovery, ObjectMapper json) {
        this.discovery = discovery;
        this.json = json;
    }

    public static void main(String[] args) {
        SpringApplication.run(Consumer.class, args);
    }

    @GetMapping("/instances")
    public int count() {
        return discovery.getInstances("order-svc").size();
    }

    @GetMapping("/fixture")
    public Map<String, String> fixture() {
        if (!compose || discovery.getInstances("java-consumer").isEmpty()) {
            throw new ResponseStatusException(HttpStatus.SERVICE_UNAVAILABLE);
        }
        return Map.of("fixture", "ggo-interop-compose");
    }

    record Relay(String javaTrace, String goTrace, String javaBaggage, String goLane,
                 String goTenant, String endpoint, int grpcPort, int maxItems) {}

    @GetMapping("/relay")
    public Relay relay(@RequestHeader("traceparent") String parent,
                       @RequestHeader("baggage") String baggage) throws IOException, InterruptedException {
        var instances = discovery.getInstances("order-svc");
        if (instances.size() != 1) {
            throw new ResponseStatusException(HttpStatus.SERVICE_UNAVAILABLE, "expected one Go instance");
        }
        var service = instances.get(0);
        var metadata = service.getMetadata();
        var grpcPort = Integer.parseInt(metadata.get("grpc.port"));
        var endpoints = Arrays.asList(metadata.getOrDefault("ggo.endpoints", "").split(","));
        var base = service.getUri().toString();
        if (!"127.0.0.1".equals(service.getHost()) || !"http".equals(metadata.get("protocol"))
                || !"gray-a".equals(metadata.get("swimlane"))
                || !endpoints.contains(base) || !endpoints.contains("grpc://127.0.0.1:" + grpcPort)) {
            throw new ResponseStatusException(HttpStatus.BAD_GATEWAY, "invalid dual-protocol metadata");
        }
        // In Compose the Go test runs on the host. Only translate loopback
        // after verifying both registered endpoints and the intended lane.
        var target = compose ? "http://host.containers.internal:" + service.getPort() : base;
        var request = HttpRequest.newBuilder(URI.create(target + "/probe")).timeout(Duration.ofSeconds(3))
                .header("traceparent", parent).header("baggage", baggage).GET().build();
        var response = http.send(request, HttpResponse.BodyHandlers.ofString());
        if (response.statusCode() != 200) {
            throw new ResponseStatusException(HttpStatus.BAD_GATEWAY, "Go probe failed");
        }
        var probe = json.readTree(response.body());
        return new Relay(parent.split("-")[1], probe.path("trace").asText(), baggage,
                probe.path("lane").asText(), probe.path("tenant").asText(), base, grpcPort,
                probe.path("maxItems").asInt());
    }
}
