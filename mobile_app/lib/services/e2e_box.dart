import 'dart:convert';

import 'package:cryptography/cryptography.dart';

/// End-to-end encryption with the PC worker (Go side: internal/e2e), so the hub
/// and the Cloudflare tunnel only forward bytes they cannot read.
///
/// Envelope: {"type":"e2e","n":<base64 nonce>,"c":<base64 ciphertext+tag>}, whose
/// plaintext is {"ts":<unix seconds>,"m":<original JSON message>}.
class E2EBox {
  static const toWorker = 'hypragent-e2e-v1:client->worker';
  static const toClient = 'hypragent-e2e-v1:worker->client';
  static const maxSkew = Duration(minutes: 5);

  /// Build-time key injected by scripts/build-apk.sh from the PC's E2E_KEY.
  static const envKey = String.fromEnvironment('E2E_KEY');

  final AesGcm _aes = AesGcm.with256bits();
  final SecretKey _key;
  final Map<String, DateTime> _seen = {};

  E2EBox._(this._key);

  /// Returns null when no key was built in: the app then talks plaintext.
  static E2EBox? fromEnvironment() {
    if (envKey.trim().isEmpty) return null;
    final bytes = base64.decode(base64.normalize(envKey.trim()));
    if (bytes.length != 32) {
      throw FormatException(
          'E2E_KEY debe medir 32 bytes, mide ${bytes.length}');
    }
    return E2EBox._(SecretKey(bytes));
  }

  static bool isEnvelope(String raw) =>
      raw.startsWith('{"type":"e2e"') || raw.contains('"type":"e2e"');

  /// Encrypts one JSON message for the PC.
  Future<String> seal(String json) async {
    final plain = utf8.encode(
      jsonEncode({
        'ts': DateTime.now().millisecondsSinceEpoch ~/ 1000,
        'm': jsonDecode(json),
      }),
    );
    final box = await _aes.encrypt(
      plain,
      secretKey: _key,
      aad: utf8.encode(toWorker),
    );
    return jsonEncode({
      'type': 'e2e',
      'n': base64.encode(box.nonce),
      'c': base64.encode([...box.cipherText, ...box.mac.bytes]),
    });
  }

  /// Decrypts one envelope from the PC and returns the original JSON message.
  /// Throws on a tampered, stale or repeated message.
  Future<String> open(String raw) async {
    final env = jsonDecode(raw) as Map<String, dynamic>;
    final nonceB64 = env['n'] as String? ?? '';
    final nonce = base64.decode(nonceB64);
    final data = base64.decode(env['c'] as String? ?? '');
    if (data.length < 16) throw const FormatException('e2e: datos cortos');
    final split = data.length - 16;
    final plain = await _aes.decrypt(
      SecretBox(data.sublist(0, split),
          nonce: nonce, mac: Mac(data.sublist(split))),
      secretKey: _key,
      aad: utf8.encode(toClient),
    );
    final inner = jsonDecode(utf8.decode(plain)) as Map<String, dynamic>;
    final sent = DateTime.fromMillisecondsSinceEpoch(
        ((inner['ts'] as num?) ?? 0).toInt() * 1000);
    final now = DateTime.now();
    if (now.difference(sent).abs() > maxSkew) {
      throw const FormatException('e2e: mensaje fuera de tiempo');
    }
    _seen.removeWhere((_, t) => now.difference(t) > maxSkew * 2);
    if (_seen.containsKey(nonceB64)) {
      throw const FormatException('e2e: mensaje repetido');
    }
    _seen[nonceB64] = now;
    return jsonEncode(inner['m']);
  }
}
