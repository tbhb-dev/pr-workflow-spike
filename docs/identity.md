<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# Run identity

Every run on the agent API has an identity. A run's identity is a SPIFFE ID of
the form spiffe://tbhb.dev/<host>/run/<run-id>, where <host> names the machine
that started the run and <run-id> names the run itself.

The service resolves each call to its run. It reads the identity presented with
the call and looks up the run it belongs to, so a caller never has to say which
run it means.

An ended run cannot report. Once a run has ended, the service refuses any
further report that resolves to it.
