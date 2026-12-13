FROM alpine:3.25.0@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc

RUN apk add --no-cache \
      openssh-client-default=10.6_p2-r0 openssh-keygen=10.6_p2-r0 openssh-server=10.6_p2-r0 \
    && adduser -D -H -s /bin/sh collector \
    && passwd -d collector \
    && adduser -D -H -s /bin/sh unrelated \
    && mkdir -m 0755 /home/collector \
    && mkdir -m 0755 /run/fxm2s-ssh \
    && mkdir -m 0750 /var/lib/fartex-ssh \
    && chgrp collector /var/lib/fartex-ssh \
    && mkdir -m 0700 /var/lib/unrelated-ssh \
    && printf '%s\n' 'unrelated synthetic private file' > /var/lib/unrelated-ssh/private \
    && chmod 0600 /var/lib/unrelated-ssh/private \
    && chown -R unrelated:unrelated /var/lib/unrelated-ssh

# A collection uses four sequential channels, including identity. A close
# acknowledgement can reach the client before sshd retires the session slot.
RUN printf '%s\n' \
      'Port 22' \
      'HostKey /run/fxm2s-ssh/host-key' \
      'PidFile /run/fxm2s-ssh/sshd.pid' \
      'AuthorizedKeysFile /run/fxm2s-ssh/authorized_keys' \
      'StrictModes yes' \
      'AuthenticationMethods publickey' \
      'PubkeyAuthentication yes' \
      'PasswordAuthentication no' \
      'KbdInteractiveAuthentication no' \
      'PermitEmptyPasswords no' \
      'PermitRootLogin no' \
      'AllowUsers collector' \
      'DisableForwarding yes' \
      'AllowTcpForwarding no' \
      'AllowStreamLocalForwarding no' \
      'AllowAgentForwarding no' \
      'X11Forwarding no' \
      'PermitTunnel no' \
      'PermitTTY no' \
      'PermitUserRC no' \
      'PermitUserEnvironment no' \
      'MaxSessions 4' \
      'LoginGraceTime 15' \
      'ChannelTimeout session=30s' \
      'UnusedConnectionTimeout 30s' \
      'ForceCommand /usr/local/bin/fartex-ssh-fixture' \
      > /etc/ssh/fartex-test.conf

RUN printf '%s\n' \
      '__REALTIME_TIMESTAMP=1767225599000000' '_SYSTEMD_UNIT=sshd.service' 'MESSAGE=before window' '' \
      '__REALTIME_TIMESTAMP=1767225600000000' '_SYSTEMD_UNIT=sshd.service' 'MESSAGE=fixture journal auth' '' \
      '__REALTIME_TIMESTAMP=1767226500000000' '_SYSTEMD_UNIT=unrelated.service' 'MESSAGE=outside allowed units' '' \
      '__REALTIME_TIMESTAMP=1767227400000000' '_SYSTEMD_UNIT=systemd-logind.service' 'MESSAGE=fixture journal login' '' \
      '__REALTIME_TIMESTAMP=1767229200000000' '_SYSTEMD_UNIT=sshd.service' 'MESSAGE=at exclusive end' '' \
      > /var/lib/fartex-ssh/journal.export \
    && printf '%s\n' \
      'type=USER_AUTH msg=audit(1767225599.000:1): res=failed' \
      'type=USER_AUTH msg=audit(1767225600.000:2): res=success' \
      'type=EXECVE msg=audit(1767226500.000:3): argc=1 a0="fixture"' \
      'type=USER_LOGIN msg=audit(1767227400.125:4): res=success' \
      'type=USER_AUTH msg=audit(1767229200.000:5): res=failed' \
      > /var/lib/fartex-ssh/audit.log \
    && printf 'process\t42\tsshd\nservice\tsshd.service\tactive\n' > /var/lib/fartex-ssh/state.tsv \
    && chgrp collector /var/lib/fartex-ssh/journal.export /var/lib/fartex-ssh/audit.log /var/lib/fartex-ssh/state.tsv \
    && chmod 0640 /var/lib/fartex-ssh/journal.export /var/lib/fartex-ssh/audit.log /var/lib/fartex-ssh/state.tsv

COPY --chmod=0755 forced-command.sh /usr/local/bin/fartex-ssh-fixture
