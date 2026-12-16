# Protoflow

[Source and setup](https://github.com/DrBlury/protoflow)

## Short description

Route events between Go handlers and follow a request across topics.

## Product introduction

Protoflow connects typed Go handlers to Watermill. A handler can read from multiple inputs and publish to several destinations. Its optional console follows recent message IDs and can replay individual dead letters on native SQLite and PostgreSQL queues.

## Demo idea

Run the parcel service. Recover the first failed label and follow its correlation ID back through the delivery timeline.

## Image description

An orange and turquoise folded kingfisher flying to the right.

## Preview

![An orange and turquoise folded kingfisher flying to the right.](social.svg)
