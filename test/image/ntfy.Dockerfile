# The ntfy server that the image tests publish to. It is in a Dockerfile because Dependabot can
# update the tag and the digest there
# (https://docs.github.com/en/code-security/reference/supply-chain-security/supported-ecosystems-and-repositories#docker).
FROM binwiederhier/ntfy:v2.40.0@sha256:d8d5029228fea8cbb61feb0b1e1cc83d4efbf883912adf2c89faeb76cc8ea757
