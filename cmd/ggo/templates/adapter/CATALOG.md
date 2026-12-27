# Adapter wiring for the contrib/CATALOG.md allowlist

| Module | Constructor | Suite | Before host.New |
| --- | --- | --- | --- |
| transport/connect | adapter.New(adapter.WithAuthenticator(auth), adapter.WithProcedurePolicy(procedure, policy)) | host.Suite{host.WithTransports(srv)} | if err := dep.Mount(srv, pattern, handler); err != nil { return err } |
| transport/grpc | adapter.New(adapter.WithAddr(":9090"), adapter.WithRegister(register), adapter.WithVerifier(adapter.AuthenticatorAdapter(auth)), adapter.WithMethodPolicy(fullMethod, policy)) | host.Suite{host.WithTransports(dep)} | |
| data/pgx | adapter.New(adapter.WithDSN(dsn)) | host.Suite{host.WithComponents(dep)} | |
| obs/otel | adapter.NewProvider(ctx, adapter.WithServiceName(service)) | host.Suite{host.WithComponents(dep)} | |
| obs/prom | adapter.NewMetrics(adapter.WithGoCollectors(true)) | host.Suite{host.WithTransports(srv)} | srv.Raw("GET", "/metrics", dep.Handler(), httpx.RequireAuth()) |
| config/yaml | adapter.NewFileSource(adapter.WithRoot(dir), adapter.WithFile("app.yaml")) | host.Suite{host.WithConfigSource(dep), host.WithConfigHandler(applyConfig)} | |
| config/k8s | adapter.New(adapter.WithMountDir(dir), adapter.WithFile("app.json")) | host.Suite{host.WithConfigSource(dep), host.WithConfigHandler(applyConfig), host.WithComponents(dep)} | |
| auth/oidc | adapter.NewVerifier(adapter.WithIssuer(issuer), adapter.WithAudience(audience), adapter.WithJWKSURL(jwksURL)) | host.Suite{host.WithComponents(dep)} | |
| openapi | adapter.NewHandler(adapter.WithServer(srv), adapter.WithTitle(service)) | host.Suite{host.WithTransports(admin)} | admin.Raw("GET", "/openapi.json", dep, httpx.RequireAuth()) |
| resilience/redis | adapter.New(adapter.WithAddr(addr), adapter.WithRate(100), adapter.WithBurst(10)) | host.Suite{host.WithComponents(dep)} | |
| config/nacos | adapter.New(adapter.WithClient(configClient), adapter.WithDataID(dataID)) | host.Suite{host.WithConfigSource(dep), host.WithConfigHandler(applyConfig), host.WithComponents(dep)} | |
| registry/nacos | adapter.New(adapter.WithClient(namingClient)) | host.Suite{host.WithComponents(dep), host.WithRegistry(dep, instance)} | |
| registry/etcd | adapter.New(adapter.WithEndpoints(addr)) | host.Suite{host.WithComponents(dep), host.WithRegistry(dep, instance)} | |
| resilience/sentinel | adapter.New(adapter.WithRuleSource(src)) | host.Suite{host.WithComponents(dep)} | |
| broker/nats | adapter.New(adapter.WithURL(url)) | host.Suite{host.WithTransports(dep)} | |
| broker/kafka | adapter.New(adapter.WithBrokers(addr), adapter.WithConsumerGroup(group)) | host.Suite{host.WithTransports(dep.AsWorkerTransport())} | |
| broker/watermill | adapter.New(adapter.WithPublisher(pub), adapter.WithSubscriber(sub)) | host.Suite{host.WithTransports(dep.AsWorkerTransport())} | |
| config/koanf | adapter.New(adapter.WithProvider(provider, parser), adapter.WithWatch(true)) | host.Suite{host.WithConfigSource(dep), host.WithConfigHandler(applyConfig), host.WithComponents(dep)} | |
| defaults | adapter.NewEnterpriseHostSuite(adapter.WithServiceName(service), adapter.WithOIDC(oidcOptions...), adapter.WithHTTP(register)) | dep | |
| flags/openfeature | adapter.New(adapter.WithProvider(provider)) | host.Suite{host.WithComponents(dep)} | |
| mcp | adapter.NewServer(adapter.WithServer(srv), adapter.WithAuthExtractor(extractor)) | host.Suite{host.WithTransports(srv)} | srv.Mount("/mcp", dep.Handler(), httpx.RequireAuth()) |
| ai | adapter.NewInstrumentor(adapter.WithMeterProvider(mp), adapter.WithTracerProvider(tp)) | host.Suite{host.WithTransports(srv)} | |
