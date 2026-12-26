"""Loopback targets for TestLiveRelayPool. Run with a TCP/UDP port number."""
import socket
import socketserver
import sys
import threading


class Echo(socketserver.BaseRequestHandler):
    def handle(self):
        while data := self.request.recv(65536):
            self.request.sendall(data)


class Server(socketserver.ThreadingTCPServer):
    allow_reuse_address = True
    daemon_threads = True


def reply(sock):
    while True:
        packet, sender = sock.recvfrom(65535)
        endpoint = f"{sender[0]}:{sender[1]}".encode()
        sock.sendto(packet + endpoint, sender)


if __name__ == "__main__":
    address = ("127.0.0.1", int(sys.argv[1]))
    with Server(address, Echo) as tcp, socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as udp:
        udp.bind(address)
        threading.Thread(target=reply, args=(udp,), daemon=True).start()
        tcp.serve_forever()
