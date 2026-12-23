# Rookery documentation

| Document | Contents |
| --- | --- |
| [Project README](../README.md) | High-level overview, prerequisites, install, and quick start |
| [Architecture](architecture.md) | System context, containers, components, data flows, storage model, C4 diagrams |
| [Operations](operations.md) | Host prerequisites, install, initialize, run, configuration, logging, VM lifecycle |
| [Networking](networking.md) | VPP networks, interfaces, addresses, ACLs, route tables, host taps, VNFs, NAT44, startup scripts |
| [LightVM templates and groups](lightvm-templates.md) | Image-backed LightVM templates, immutable versions, managed groups, member lifecycle, Terraform |
| [API and access](api.md) | mTLS HTTP/gRPC listeners, Terraform provider, protobuf design, endpoint reference |
| [Development](development.md) | Build, test, UI, release, protobuf generation |
| [Go review agent](go-review-agent.md) | Review method, Rookery-specific failure modes, severity, and checklist for AI code reviewers |
| [API design](api-design.md) | Deep protobuf/API generation and validation notes |
| [Disk throttling classes](designs/disk-throttle-classes.md) | Reusable QEMU disk throttling policy design and implementation plan |
