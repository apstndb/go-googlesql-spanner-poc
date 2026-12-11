CREATE TABLE Samples (Id INT64 NOT NULL, Seq INT64 NOT NULL, Payload STRING(100) NOT NULL) PRIMARY KEY (Id);
CREATE INDEX SamplesBySeq ON Samples(Seq) STORING (Payload);
CREATE INDEX SamplesByPayload ON Samples(Payload);
